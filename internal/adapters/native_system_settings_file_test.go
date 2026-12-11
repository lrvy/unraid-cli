package adapters

import (
	"errors"
	"os"
	"testing"
)

func TestNativeSystemSettingsFilePermissions(t *testing.T) {
	n := systemFixture(t)
	path := n.path(dynamixCFG)
	for _, tc := range []struct {
		name   string
		secret bool
		mode   os.FileMode
	}{
		{"normal", false, 0640},
		{"credential", true, 0600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Chmod(path, 0640); err != nil {
				t.Fatal(err)
			}
			before, err := n.getConfig(dynamixCFG)
			if err != nil {
				t.Fatal(err)
			}
			if tc.secret {
				if err := n.writeSettingsFile(dynamixCFG, before, before, true); err != nil {
					t.Fatal(err)
				}
				if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
					t.Fatal("re-entering an existing credential retained broad file permissions")
				}
			}
			next := append(append([]byte(nil), before...), []byte("# test setting\n")...)
			if err := n.writeSettingsFile(dynamixCFG, before, next, tc.secret); err != nil {
				t.Fatal(err)
			}
			if st, err := os.Stat(path); err != nil || st.Mode().Perm() != tc.mode {
				t.Fatalf("settings permissions differ from %o", tc.mode)
			}
			if err := n.writeSettingsFile(dynamixCFG, before, next, tc.secret); !errors.Is(err, ErrNotApplied) {
				t.Fatal("changed configuration was overwritten")
			}
		})
	}
}

func TestNativeSystemFirstCredentialFile(t *testing.T) {
	n := systemFixture(t)
	if err := os.Remove(n.path(dynamixCFG)); err != nil {
		t.Fatal(err)
	}
	data := []byte("[ssmtp]\n# synthetic field\n")
	if err := n.writeSettingsFile(dynamixCFG, nil, data, true); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(n.path(dynamixCFG))
	if err != nil || string(actual) != string(data) {
		t.Fatal("new credential configuration was not published")
	}
	info, err := os.Stat(n.path(dynamixCFG))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("new credential configuration lacks owner-only permissions")
	}
}
