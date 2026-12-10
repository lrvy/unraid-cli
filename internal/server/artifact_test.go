package server

import (
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"testing"
)

func TestMultipartArtifactRechecksTargetGrant(t *testing.T) {
	f := setup(t)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	file, e := form.CreateFormFile("file", "fixture.dat")
	if e != nil {
		t.Fatal(e)
	}
	payload := []byte{0, 1, 2, 255}
	if _, e = file.Write(payload); e != nil {
		t.Fatal(e)
	}
	if e = form.Close(); e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("POST", base+"/artifacts", &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	r.Header.Set("Authorization", "Bearer "+f.admin)
	r.Header.Set("X-Action", "docker.inspect.get")
	r.Header.Set("X-Target", first)
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, r)
	meta := check(t, w, 200)
	path := "/artifacts/" + meta["id"].(string)
	if meta["filename"] != "fixture.dat" || meta["target"] != first {
		t.Fatal("artifact metadata mismatch")
	}
	f.restart()
	w = f.req("GET", path, f.admin, "", nil)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), payload) {
		t.Fatal("artifact bytes not persisted")
	}
	f.state.Tokens[0].Targets = []string{second}
	f.save()
	check(t, f.req("GET", path, f.admin, "", nil), 403)
}
