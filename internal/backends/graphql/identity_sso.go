package graphql

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

const ssoListQuery = "query AgentSSOProviders { oidcProviders { id name } }"
const ssoOneQuery = "query AgentSSOProvider($id:PrefixedID!) { oidcProvider(id:$id) { id name } }"

const ssoConfigQuery = "query AgentSSOConfig { oidcConfiguration { defaultAllowedOrigins providers { id name clientId issuer authorizationEndpoint tokenEndpoint jwksUri scopes authorizationRuleMode authorizationRules { claim operator value } } } }"
const ssoSave = "mutation AgentSSOSubject($input:JSON!) { updateSettings(input:$input) { restartRequired } }"

func SSOAction(id string) bool {
	return id == catalog.SSOProviders || id == catalog.SSOAllow || id == catalog.SSORevoke || catalog.SSOProviderWrite(id)
}

type SSOProvider struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func normalizeSSOID(id string) string {
	if _, v, p := strings.Cut(id, ":"); p {
		return v
	}
	return id
}
func (g *GraphQLBackend) SSOProviders(ctx context.Context, id string) (adapters.List[SSOProvider], error) {
	out := adapters.List[SSOProvider]{Items: []SSOProvider{}}
	if g.key == "" {
		return out, unavailable
	}
	if id != "" {
		var res struct {
			Provider *SSOProvider `json:"oidcProvider"`
		}
		if _, e := g.queryVariables(ctx, ssoOneQuery, map[string]any{"id": id}, &res); e != nil || res.Provider == nil {
			return out, unavailable
		}
		out.Items = append(out.Items, *res.Provider)
	} else {
		var res struct {
			Providers []SSOProvider `json:"oidcProviders"`
		}
		if _, e := g.query(ctx, ssoListQuery, &res); e != nil || res.Providers == nil {
			return out, unavailable
		}
		out.Items = res.Providers
	}
	seen := map[string]bool{}
	for i := range out.Items {
		row := &out.Items[i]
		row.ID = normalizeSSOID(row.ID)
		if !(catalog.Action{Target: "oidc"}).ValidScope("oidc:"+row.ID) || row.Name == "" || (id != "" && id != row.ID) || seen[row.ID] {
			return adapters.List[SSOProvider]{}, unavailable
		}
		seen[row.ID] = true
	}
	return out, nil
}

type ssoRule struct {
	Claim    string   `json:"claim"`
	Operator string   `json:"operator"`
	Value    []string `json:"value"`
}
type effectiveSSORules struct {
	Rules []ssoRule
	Mode  string
}

// Compare the complete public authentication settings, excluding provider
// credentials and presentation fields. The official API can be ahead of disk.
type ssoProviderConfig struct {
	ID                    string    `json:"id"`
	Name                  string    `json:"name"`
	ClientID              string    `json:"clientId"`
	Issuer                string    `json:"issuer"`
	AuthorizationEndpoint string    `json:"authorizationEndpoint"`
	TokenEndpoint         string    `json:"tokenEndpoint"`
	JWKSURI               string    `json:"jwksUri"`
	Scopes                []string  `json:"scopes"`
	Mode                  string    `json:"authorizationRuleMode"`
	Rules                 []ssoRule `json:"authorizationRules"`
}
type ssoConfigView struct {
	Origins   []string            `json:"defaultAllowedOrigins"`
	Providers []ssoProviderConfig `json:"providers"`
}

func (g *GraphQLBackend) readSSOView(ctx context.Context) (ssoConfigView, error) {
	var res struct {
		Config *ssoConfigView `json:"oidcConfiguration"`
	}
	if g.key == "" {
		return ssoConfigView{}, unavailable
	}
	if _, e := g.query(ctx, ssoConfigQuery, &res); e != nil || res.Config == nil || res.Config.Providers == nil {
		return ssoConfigView{}, unavailable
	}
	return *res.Config, nil
}

var ssoOperators = map[string]string{"EQUALS": "equals", "CONTAINS": "contains", "STARTS_WITH": "startsWith", "ENDS_WITH": "endsWith"}

func (view *ssoConfigView) normalize(official bool) bool {
	if view.Origins == nil {
		view.Origins = []string{}
	}
	for i := range view.Providers {
		p := &view.Providers[i]
		if official {
			p.ID = normalizeSSOID(p.ID)
			p.Mode = strings.ToLower(p.Mode)
		}
		if p.Mode == "" {
			p.Mode = "or"
		}
		if p.Rules == nil {
			p.Rules = []ssoRule{}
		}
		if p.ID == "" || p.ClientID == "" || p.Name == "" || len(p.Scopes) == 0 || (p.Mode != "or" && p.Mode != "and") {
			return false
		}
		for n := range p.Rules {
			rule := &p.Rules[n]
			if official {
				rule.Operator = ssoOperators[rule.Operator]
			}
			if rule.Claim == "" || rule.Operator == "" || len(rule.Value) == 0 {
				return false
			}
		}
	}
	return true
}

// Keep unknown provider fields, native PKCE options and the redirect-origin
// list intact when using the official whole-namespace settings mutation.
type ssoDocument struct {
	config    map[string]json.RawMessage
	providers []map[string]json.RawMessage
	index     int
	rules     effectiveSSORules
}

func ssoDiskPath() string {
	dir := os.Getenv("PATHS_CONFIG_MODULES")
	if dir == "" {
		dir = "/boot/config/plugins/dynamix.my.servers/configs"
	}
	name := "oidc.json"
	if v := os.Getenv("PATHS_OIDC_JSON"); v != "" {
		name = filepath.Base(v)
	}
	return filepath.Join(dir, name)
}
func readSSODocument() (d ssoDocument, err error) {
	p := ssoDiskPath()
	fileInfo, e := os.Lstat(p)
	if e != nil || !fileInfo.Mode().IsRegular() {
		return d, unavailable
	}
	f, e := os.Open(p)
	if e != nil {
		return d, unavailable
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !os.SameFile(st, fileInfo) || !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return d, unavailable
	}
	b, e := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if e != nil || len(b) > 1<<20 || !jsontext.Value(b).IsValid() || json.Unmarshal(b, &d.config) != nil || json.Unmarshal(d.config["providers"], &d.providers) != nil {
		return d, unavailable
	}
	seen := map[string]bool{}
	d.index = -1
	for i, provider := range d.providers {
		var id string
		if json.Unmarshal(provider["id"], &id) != nil || id == "" || seen[id] {
			return d, unavailable
		}
		seen[id] = true
		// The upstream settings handler transforms these UI-only fields on save.
		// Refuse an unexpected persisted form instead of rewriting unrelated rules.
		if provider["authorizationMode"] != nil || provider["simpleAuthorization"] != nil {
			return d, unavailable
		}
		if id == "unraid.net" {
			d.index = i
		}
	}
	if d.index < 0 {
		return d, unavailable
	}
	err = d.selectRules(d.index)
	return d, err
}
func (d *ssoDocument) selectRules(index int) error {
	d.index = index
	provider := d.providers[index]
	d.rules = effectiveSSORules{Mode: "or", Rules: []ssoRule{}}
	if mode := provider["authorizationRuleMode"]; mode != nil && json.Unmarshal(mode, &d.rules.Mode) != nil {
		return unavailable
	}
	if d.rules.Mode == "" {
		d.rules.Mode = "or"
	}
	if raw := provider["authorizationRules"]; raw != nil {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if dec.Decode(&d.rules.Rules) != nil {
			return unavailable
		}
	}
	if d.rules.Rules == nil {
		d.rules.Rules = []ssoRule{}
	}
	return nil
}
func (d *ssoDocument) applySubject(sub string, add bool) error {
	rules := d.rules.Rules
	index := -1
	for i, r := range rules {
		if r.Claim == "sub" && r.Operator == "equals" {
			if index != -1 {
				return unavailable
			}
			index = i
		}
	}
	if index < 0 {
		if !add {
			return nil
		}
		// Introducing a new conjunct would restrict every other subject.
		if d.rules.Mode == "and" && len(rules) > 0 {
			return unavailable
		}
		rules = append(rules, ssoRule{Claim: "sub", Operator: "equals", Value: []string{sub}})
	} else {
		value := rules[index].Value
		if add {
			if !slices.Contains(value, sub) {
				rules[index].Value = append(value, sub)
			}
		} else {
			value = slices.DeleteFunc(value, func(v string) bool { return v == sub })
			if len(value) == 0 {
				// Dropping the last restriction in a conjunctive policy can
				// widen another rule. Leave that change to the native policy editor.
				if d.rules.Mode == "and" && len(rules) > 1 {
					return unavailable
				}
				rules = slices.Delete(rules, index, index+1)
			} else {
				rules[index].Value = value
			}
		}
	}
	d.rules.Rules = rules
	b, e := json.Marshal(rules)
	if e != nil {
		return unavailable
	}
	d.providers[d.index]["authorizationRules"] = b
	return nil
}
func (d *ssoDocument) document(redact bool, secretFor string) (map[string]json.RawMessage, error) {
	providers := make([]map[string]json.RawMessage, 0, len(d.providers))
	for _, p := range d.providers {
		row := map[string]json.RawMessage{}
		var id string
		if json.Unmarshal(p["id"], &id) != nil {
			return nil, unavailable
		}
		for k, v := range p {
			if redact && k == "clientSecret" && id != secretFor {
				continue
			}
			row[k] = v
		}
		providers = append(providers, row)
	}
	b, e := json.Marshal(providers)
	if e != nil {
		return nil, unavailable
	}
	out := map[string]json.RawMessage{}
	for k, v := range d.config {
		out[k] = v
	}
	out["providers"] = b
	return out, nil
}

var ssoVersionKey = func() []byte { k := make([]byte, 32); rand.Read(k); return k }()

func (d *ssoDocument) fingerprint() (string, error) {
	doc, e := d.document(false, "")
	if e != nil {
		return "", e
	}
	b, e := json.Marshal(doc)
	if e != nil {
		return "", unavailable
	}
	var canonical any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&canonical) != nil {
		return "", unavailable
	}
	b, e = json.Marshal(canonical)
	if e != nil {
		return "", unavailable
	}
	m := hmac.New(sha256.New, ssoVersionKey)
	m.Write(b)
	return hex.EncodeToString(m.Sum(nil)), nil
}
func (g *GraphQLBackend) ssoSnapshot(ctx context.Context) (ssoDocument, error) {
	d, e := readSSODocument()
	if e != nil {
		return d, e
	}
	runtime, e := g.readSSOView(ctx)
	if e != nil {
		return d, e
	}
	var diskView ssoConfigView
	b, e := json.Marshal(d.config)
	if e != nil || json.Unmarshal(b, &diskView) != nil || !diskView.normalize(false) || !runtime.normalize(true) || !reflect.DeepEqual(runtime, diskView) {
		return d, unavailable
	}
	return d, nil
}
func (g *GraphQLBackend) SSOVersion(ctx context.Context) (string, error) {
	d, e := g.ssoSnapshot(ctx)
	if e != nil {
		return "", e
	}
	return d.fingerprint()
}
func (g *GraphQLBackend) SSOChange(ctx context.Context, a catalog.Action, input catalog.M, secret string) (adapters.Reference, error) {
	keys, e := a.Targets(input)
	if (!catalog.SSOProviderWrite(a.ID) && a.ID != catalog.SSOAllow && a.ID != catalog.SSORevoke) || e != nil || adapters.CheckIdentityGrant(ctx, a.ID, keys) != nil {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	d, e := g.ssoSnapshot(ctx)
	if e != nil {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	before, e := d.fingerprint()
	if e != nil {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	secretFor := ""
	ref := "oidc:unraid.net:subject-rule-verified"
	if catalog.SSOProviderWrite(a.ID) {
		if err := d.applyProvider(a.ID, input, secret); err != nil {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		if secret != "" {
			secretFor = input["target"].(string)
		}
		ref = keys[0] + ":configuration-verified"
	} else if secret != "" || d.applySubject(input["subject"].(string), a.ID == catalog.SSOAllow) != nil {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	want, e := d.fingerprint()
	if e != nil {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	current, e := g.SSOVersion(ctx)
	if e != nil || current != before {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	if want != before {
		doc, e := d.document(true, secretFor)
		if e != nil {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		var data struct {
			Updated *struct {
				Restart *bool `json:"restartRequired"`
			} `json:"updateSettings"`
		}
		// The official settings handler may run issuer discovery before
		// persisting. Preserve the authenticated transport and redirect policy.
		writer := *g
		writer.client = &http.Client{Transport: g.client.Transport, Jar: g.client.Jar, CheckRedirect: g.client.CheckRedirect, Timeout: 30 * time.Second}
		if _, e = writer.queryVariables(ctx, ssoSave, map[string]any{"input": map[string]any{"sso": doc}}, &data); e != nil || data.Updated == nil || data.Updated.Restart == nil {
			return adapters.Reference{}, errors.New("SSO update unconfirmed")
		}
	}
	verified, e := g.SSOVersion(ctx)
	if e != nil || verified != want {
		return adapters.Reference{}, unavailable
	}
	return adapters.Reference{Ref: ref}, nil
}
