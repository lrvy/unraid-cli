package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

var imageID = regexp.MustCompile("^sha256:[0-9a-f]{64}$")
var imageRef = regexp.MustCompile(`^([a-z0-9]+([.-][a-z0-9]+)*(:[0-9]{1,5})?/)?([a-z0-9]+([_.-]+[a-z0-9]+)*/)*[a-z0-9]+([_.-]+[a-z0-9]+)*(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}|@sha256:[0-9a-f]{64})$`)

type DockerImage struct {
	ID      string   `json:"id"`
	Tags    []string `json:"tags"`
	Digests []string `json:"digests"`
}
type engineImage struct {
	ID                    string
	RepoTags, RepoDigests []string
}

func (v engineImage) value() (DockerImage, error) {
	if !imageID.MatchString(v.ID) {
		return DockerImage{}, errTarget
	}
	i := DockerImage{v.ID, append([]string{}, v.RepoTags...), append([]string{}, v.RepoDigests...)}
	slices.Sort(i.Tags)
	slices.Sort(i.Digests)
	return i, nil
}

var errEngineAbsent = errors.New("Engine resource absent")

func (d *Docker) engine(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, e := http.NewRequestWithContext(ctx, method, "http://docker"+path, body)
	if e != nil {
		return nil, e
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := d.client
	if method == http.MethodPost && strings.HasPrefix(path, "/images/create?") {
		// Image pulls can download many layers. Keep the Unix-socket dial
		// timeout and give the bounded progress stream a separate deadline.
		client = &http.Client{Transport: client.Transport, CheckRedirect: client.CheckRedirect, Timeout: 30 * time.Minute}
	}
	r, e := client.Do(req)
	if e != nil {
		return nil, e
	}
	if r.StatusCode >= 200 && r.StatusCode < 300 {
		return r, nil
	}
	r.Body.Close()
	if r.StatusCode == 404 {
		return nil, errEngineAbsent
	}
	// Do not expose registry diagnostics, which may contain private data.
	return nil, errors.New("Engine resource request rejected")
}
func (d *Docker) image(ctx context.Context, ref string) (DockerImage, error) {
	if !(imageID.MatchString(ref) || imageRef.MatchString(ref)) || len(ref) > 255 {
		return DockerImage{}, errTarget
	}
	r, e := d.engine(ctx, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil)
	if e != nil {
		return DockerImage{}, e
	}
	defer r.Body.Close()
	var row engineImage
	if e = json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&row); e != nil {
		return DockerImage{}, e
	}
	if imageID.MatchString(ref) && row.ID != ref {
		return DockerImage{}, errTarget
	}
	return row.value()
}
func (d *Docker) Images(ctx context.Context, id string) (List[DockerImage], error) {
	out := List[DockerImage]{Items: []DockerImage{}}
	if id != "" {
		if !imageID.MatchString(id) {
			return out, errTarget
		}
		i, e := d.image(ctx, id)
		if e == nil {
			out.Items = append(out.Items, i)
		}
		return out, e
	}
	r, e := d.engine(ctx, http.MethodGet, "/images/json?all=true", nil)
	if e != nil {
		return out, e
	}
	defer r.Body.Close()
	var rows []engineImage
	if e = json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&rows); e != nil {
		return out, e
	}
	for _, row := range rows {
		i, e := row.value()
		if e != nil {
			return List[DockerImage]{}, e
		}
		out.Items = append(out.Items, i)
	}
	return out, nil
}
func (d *Docker) ImageVersion(ctx context.Context, ref string, absentOK bool) (string, error) {
	i, e := d.image(ctx, ref)
	if absentOK && errors.Is(e, errEngineAbsent) {
		return hash("absent:" + ref), nil
	}
	if e != nil {
		return "", e
	}
	b, _ := json.Marshal(i)
	return hash(string(b)), nil
}
func (d *Docker) PullImage(ctx context.Context, ref string) (Reference, error) {
	if authorize(ctx, "docker.image.pull", "image:"+ref) != nil || !imageRef.MatchString(ref) || imageID.MatchString(ref) || len(ref) > 255 {
		return Reference{}, ErrNotApplied
	}
	return d.pullReference(ctx, ref)
}
func (d *Docker) pullReference(ctx context.Context, ref string) (Reference, error) {
	if !imageRef.MatchString(ref) || imageID.MatchString(ref) || len(ref) > 255 {
		return Reference{}, ErrNotApplied
	}
	idx := strings.LastIndexByte(ref, '@')
	if idx < 0 {
		idx = strings.LastIndexByte(ref, ':')
	}
	q := url.Values{"fromImage": {ref[:idx]}, "tag": {ref[idx+1:]}}
	r, e := d.engine(ctx, http.MethodPost, "/images/create?"+q.Encode(), nil)
	if e != nil {
		return Reference{}, e
	}
	defer r.Body.Close()
	input := &io.LimitedReader{R: r.Body, N: 16 << 20}
	dec := json.NewDecoder(input)
	var digest string
	completed := false
	for {
		var event struct {
			Status, Error string
			ErrorDetail   *struct{ Message string }
		}
		e = dec.Decode(&event)
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil || event.Error != "" || event.ErrorDetail != nil {
			return Reference{}, errors.New("image pull did not finish")
		}
		if value, ok := strings.CutPrefix(event.Status, "Digest: "); ok && imageID.MatchString(value) {
			digest = value
		}
		if strings.HasPrefix(event.Status, "Status: Downloaded newer image for ") || strings.HasPrefix(event.Status, "Status: Image is up to date for ") {
			completed = true
		}
	}
	if digest == "" || !completed || input.N == 0 || ref[idx] == '@' && ref[idx+1:] != digest {
		return Reference{}, errors.New("missing pull evidence")
	}
	img, e := d.image(ctx, ref)
	if e != nil || !slices.ContainsFunc(img.Digests, func(value string) bool {
		repo, readDigest, ok := strings.Cut(value, "@")
		return ok && readDigest == digest && canonicalRepository(repo) == canonicalRepository(ref[:idx])
	}) {
		return Reference{}, errors.New("missing pulled image digest")
	}
	return Reference{Ref: img.ID}, nil
}
func canonicalRepository(repo string) string {
	repo = strings.TrimPrefix(strings.TrimPrefix(repo, "index.docker.io/"), "docker.io/")
	if !strings.Contains(repo, "/") {
		return "library/" + repo
	}
	return repo
}
func (d *Docker) RemoveImage(ctx context.Context, id string) (Reference, error) {
	if !imageID.MatchString(id) || authorize(ctx, "docker.image.remove", "image:"+id) != nil {
		return Reference{}, ErrNotApplied
	}
	r, e := d.engine(ctx, http.MethodDelete, "/images/"+id+"?force=false&noprune=true", nil)
	if e != nil {
		return Reference{}, e
	}
	r.Body.Close()
	if _, e = d.image(ctx, id); !errors.Is(e, errEngineAbsent) {
		return Reference{}, errors.New("image absence unverified")
	}
	return Reference{Ref: "absent:" + id}, nil
}
