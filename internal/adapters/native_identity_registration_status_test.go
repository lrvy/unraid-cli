package adapters

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRegistrationPublicStatus(t *testing.T) {
	n := newRegistrationFixture(t)
	for _, tc := range []struct{ vars, want string }{
		{"regTy=\"Pro\"\nregCheck=\"\"\n", "PRO"},
		{"regTy=\"unregistered\"\nregCheck=\"\"\n", "UNREGISTERED"},
		{"regCheck=EEXPIRED\nregTy=\"Trial expired\"\n", "EEXPIRED"},
		{"regCheck=\"ENOFLASH7\"\nregFILE=/dev/null\nregGUID=private-fixture\nregTo=private-fixture\nemail=private-fixture\ncsrf_token=private-fixture\n", "ENOFLASH7"},
		{"regCheck=ENOKEYFILE2\nregTy=private-fixture\n", "ENOKEYFILE2"},
		{"regCheck=\"\"\nregTy=Starter\n[ignored]\nregCheck=private-fixture\n", "STARTER"},
	} {
		writeRegistrationFixture(t, n, registrationVarsFile, tc.vars)
		out, err := n.RegistrationStatus(t.Context())
		if err != nil || out.State != tc.want {
			t.Fatal("wrong registration projection")
		}
		b, err := json.Marshal(out)
		if err != nil || string(b) != `{"state":"`+tc.want+`"}` {
			t.Fatal("registration response contains unexpected fields")
		}
	}
	// The registration-status operation needs only var.ini, even when a
	// selected key points at a directory that is unsafe to read as a file.
	if err := os.Mkdir(filepath.Join(n.path("/boot/config"), "Pro.key"), 0700); err != nil {
		t.Fatal(err)
	}
	writeRegistrationFixture(t, n, registrationVarsFile, "regCheck=\"\"\nregTy=Pro\nregFILE=/boot/config/Pro.key\n")
	if out, err := n.RegistrationStatus(t.Context()); err != nil || out.State != "PRO" {
		t.Fatal("status depended on opening the selected license file")
	}
	for _, vars := range []string{"", "regTy=Pro\n", "regCheck=\"\"\n", "regCheck=private-fixture\nregTy=Pro\n", "regCheck=ENOFLASH8\n", "regCheck=EGUID\nregCheck=PRO\n", "regCheck=\"TRIAL\n", "regCheck=\"\"\nregTy=private-fixture\n"} {
		writeRegistrationFixture(t, n, registrationVarsFile, vars)
		if out, err := n.RegistrationStatus(t.Context()); err == nil || out.State != "" {
			t.Fatal("malformed native status reached response")
		}
	}
}
