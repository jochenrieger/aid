package state

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOperatorReadsExistingIdentityWithoutProvisioningOrToken(t *testing.T) {
	dir := stateDirectory(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "absent")
	if _, err := ReadOperatorHostID(missing); err == nil {
		t.Fatal("missing identity accepted")
	}
	if _, err := ReadOperatorToken(missing); err == nil {
		t.Fatal("missing token accepted")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("read provisioned state")
	}
	installation := Installation{HostID: strings.Repeat("A", 43), Key: [32]byte{1}}
	raw, _ := json.Marshal(installation)
	if err := os.WriteFile(filepath.Join(dir, "installation.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	host, err := ReadOperatorHostID(dir)
	if err != nil || host != installation.HostID {
		t.Fatal(host, err)
	}
	for _, name := range []string{"auth.token", "instance.lock", "setup.json"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatal("read created", name)
		}
	}
	secret := strings.Repeat("A", 43)
	if err := os.WriteFile(filepath.Join(dir, "auth.token"), []byte(secret+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadOperatorToken(dir)
	if err != nil || got != secret {
		t.Fatal("valid existing token refused", err)
	}
	if err := os.Chmod(filepath.Join(dir, "auth.token"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOperatorHostID(dir); err != nil {
		t.Fatal("identity read touched token", err)
	}
	if _, err := ReadOperatorToken(dir); err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), dir) {
		t.Fatal("unsafe token accepted or private diagnostics")
	}
}

func TestOperatorIdentityRejectsMalformedOrNoncanonicalWithoutRepair(t *testing.T) {
	dir := stateDirectory(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	valid, _ := json.Marshal(Installation{HostID: strings.Repeat("A", 43), Key: [32]byte{1}})
	for _, raw := range [][]byte{
		[]byte(`{}`), append(append([]byte{}, valid...), []byte(` {}`)...),
		bytes.Replace(valid, []byte(`"hostId":`), []byte(`"hostId":"duplicate","hostId":`), 1),
		bytes.Replace(valid, []byte(`"key":`), []byte(`"unknown":true,"key":`), 1),
		bytes.Replace(valid, []byte(strings.Repeat("A", 43)), []byte(strings.Repeat("A", 42)+"B"), 1),
		[]byte(`{"hostId":"` + strings.Repeat("A", 43) + `","key":[1]}`),
		[]byte(`{"hostId":"` + strings.Repeat("A", 43) + `","key":null}`),
		[]byte(`{"hostId":"` + strings.Repeat("A", 43) + `","key":"AQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}`),
	} {
		file := filepath.Join(dir, "installation.json")
		if err := os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadOperatorHostID(dir); err == nil {
			t.Fatal("malformed identity accepted")
		}
		after, _ := os.ReadFile(file)
		if !bytes.Equal(raw, after) {
			t.Fatal("identity repaired")
		}
	}
	if err := os.Remove(filepath.Join(dir, "installation.json")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(filepath.Dir(dir), "identity-target")
	if err := os.WriteFile(target, valid, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "installation.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOperatorHostID(dir); err == nil {
		t.Fatal("identity link followed")
	}
}
