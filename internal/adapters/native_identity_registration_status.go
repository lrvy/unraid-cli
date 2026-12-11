package adapters

import (
	"bytes"
	"context"
	"regexp"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

type RegistrationStatus struct {
	State string `json:"state"`
}

var publicRegistrationCode = regexp.MustCompile(catalog.RegistrationStatePattern)

func (n *NativeIdentity) RegistrationStatus(ctx context.Context) (RegistrationStatus, error) {
	if err := ctx.Err(); err != nil {
		return RegistrationStatus{}, err
	}
	raw, err := systemFile(n.path("/var/local/emhttp/var.ini"), 1<<20)
	if err != nil {
		return RegistrationStatus{}, errTarget
	}
	defer clear(raw)
	var check, tier string
	seen := map[string]bool{}
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, []byte{'['}) {
			break
		}
		key, value, ok := bytes.Cut(line, []byte{'='})
		if !ok {
			continue
		}
		k := string(bytes.TrimSpace(key))
		if k != "regCheck" && k != "regTy" {
			continue
		}
		if seen[k] {
			return RegistrationStatus{}, errTarget
		}
		seen[k] = true
		v := strings.TrimSpace(string(value))
		if strings.HasPrefix(v, `"`) {
			if len(v) < 2 || v[len(v)-1] != '"' {
				return RegistrationStatus{}, errTarget
			}
			v = v[1 : len(v)-1]
		}
		if k == "regCheck" {
			check = v
		} else {
			tier = v
		}
	}
	if !seen["regCheck"] {
		return RegistrationStatus{}, errTarget
	}
	if check == "" {
		check = tier
	}
	state := strings.ToUpper(check)
	if !publicRegistrationCode.MatchString(state) {
		return RegistrationStatus{}, errTarget
	}
	return RegistrationStatus{State: state}, nil
}

func (f FakeIdentity) RegistrationStatus(context.Context) (RegistrationStatus, error) {
	defer f.locked("registrationStatus")()
	if f.Versions["host"] == "" || f.Fail["host"] {
		return RegistrationStatus{}, errTarget
	}
	switch len(f.identity.licenseFiles) {
	case 0:
		return RegistrationStatus{State: "ENOKEYFILE"}, nil
	case 1:
		for name := range f.identity.licenseFiles {
			tier := strings.ToUpper(strings.TrimSuffix(name, ".key"))
			if publicRegistrationCode.MatchString(tier) {
				return RegistrationStatus{State: tier}, nil
			}
		}
		return RegistrationStatus{}, errTarget
	default:
		return RegistrationStatus{State: "EGUID1"}, nil
	}
}
