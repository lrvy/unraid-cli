package adapters

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type identitySimulation struct {
	accounts       map[string]simulatedUser
	authorizedKeys string
	licenseFiles   map[string]string
}
type simulatedUser struct{ description, passwordProof string }

func simulatedPassword(user, secret string) string {
	m := hmac.New(sha256.New, accountVersionKey)
	m.Write([]byte(user + "\x00" + secret))
	return hex.EncodeToString(m.Sum(nil))
}

// UserMatches lets HTTP tests verify the simulated native state without
// retaining cleartext passwords in the model or returning them in receipts.
func (f *FakeState) UserMatches(user, description, secret string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.identity.accounts[user]
	return ok && (description == "" || u.description == description) && (secret == "" || u.passwordProof == simulatedPassword(user, secret))
}

func (f FakeIdentity) UserVersion(ctx context.Context, action, key string) (string, error) {
	defer f.locked("version")()
	user, ok := strings.CutPrefix(key, "user:")
	if !ok || !accountName.MatchString(user) {
		return "", errTarget
	}
	exists := slices.Contains(f.Names, user)
	switch action {
	case userCreate:
		if exists || user == "root" {
			return "", errTarget
		}
		return "absent:" + f.Versions[key], nil
	case userDelete, userPassword, userUpdate:
		if !exists || (action == userDelete && user == "root") || f.Versions[key] == "" {
			return "", errTarget
		}
		return f.Versions[key], nil
	default:
		return "", errTarget
	}
}
func (f FakeIdentity) ChangeUser(ctx context.Context, action, user, desc, secret string) (Reference, error) {
	key := "user:" + user
	if err := authorize(ctx, action, key); err != nil {
		return Reference{}, err
	}
	defer f.locked("changeUser")()
	found := slices.Contains(f.Names, user)
	if f.Fail[key] {
		return Reference{}, ErrNotApplied
	}
	if f.identity.accounts == nil {
		f.identity.accounts = map[string]simulatedUser{}
	}
	u := f.identity.accounts[user]
	switch action {
	case userCreate:
		if found || !validPassword(secret) || !accountDescription.MatchString(desc) {
			return Reference{}, ErrNotApplied
		}
		f.Names = append(f.Names, user)
		f.identity.accounts[user] = simulatedUser{desc, simulatedPassword(user, secret)}
	case userUpdate:
		if !found || !accountDescription.MatchString(desc) {
			return Reference{}, ErrNotApplied
		}
		u.description = desc
		f.identity.accounts[user] = u
	case userPassword:
		if !found || !validPassword(secret) {
			return Reference{}, ErrNotApplied
		}
		u.passwordProof = simulatedPassword(user, secret)
		f.identity.accounts[user] = u
	case userDelete:
		if !found || user == "root" {
			return Reference{}, ErrNotApplied
		}
		delete(f.identity.accounts, user)
		f.Names = slices.DeleteFunc(f.Names, func(v string) bool { return v == user })
	default:
		return Reference{}, ErrNotApplied
	}
	f.Versions[key] = disk.ID()
	if action == userDelete {
		return Reference{Ref: key + ":absent"}, nil
	}
	return Reference{Ref: key + ":verified"}, nil
}
