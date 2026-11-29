package catalogueprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func encoded(t *testing.T, r Registration) []byte {
	t.Helper()
	data, err := Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func reject(t *testing.T, data []byte, expected Expectations) {
	t.Helper()
	r, digest, err := Decode(data, expected)
	if err == nil || digest != "" || !reflect.DeepEqual(r, Registration{}) {
		t.Fatal("refusal exposed a record or digest")
	}
	if err != nil && err.Error() != "catalogue-registration-invalid" && err.Error() != "catalogue-registration-selection-mismatch" && err.Error() != "catalogue-registration-expectations-invalid" {
		t.Fatal("error did not use a fixed safe message")
	}
}

func TestDigestUsesExactImmutableBytes(t *testing.T) {
	r := external()
	compact := encoded(t, r)
	// Move a member and add whitespace without changing its interpreted record.
	reordered := []byte(" \n{ \"mode\":\"external\", " + strings.TrimPrefix(strings.Replace(string(compact), `,"mode":"external"`, "", 1), "{") + "\t\n")
	var previous string
	for _, data := range [][]byte{compact, reordered} {
		got, digest, err := Decode(data, expectations())
		hash := sha256.Sum256(data)
		if err != nil || !reflect.DeepEqual(got, r) || digest != hex.EncodeToString(hash[:]) {
			t.Fatal("digest did not preserve input bytes", err)
		}
		if previous != "" && digest == previous {
			t.Fatal("digest was computed from a reserialization")
		}
		previous = digest
	}
}

func TestExpectationsAreMandatoryAndExact(t *testing.T) {
	data := encoded(t, external())
	for _, edit := range []func(*Expectations){
		func(e *Expectations) { e.HostID = "" },
		func(e *Expectations) { e.StateDirectory = "" },
		func(e *Expectations) { e.ProducerID = "" },
		func(e *Expectations) { e.HostID = "B" + fixtureHost[1:] },
		func(e *Expectations) { e.StateDirectory += "-other" },
		func(e *Expectations) { e.ProducerID = "pr_BAAAAAAAAAAAAAAAAAAAAA" },
		func(e *Expectations) { e.StateDirectory += "/../aid-state" },
		func(e *Expectations) { e.ProducerID += "/../" + fixtureProducer },
	} {
		e := expectations()
		edit(&e)
		reject(t, data, e)
	}
}

func TestStrictRegistrationObjectsAndTypes(t *testing.T) {
	data := encoded(t, bundled())
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		t.Fatal("invalid fixture")
	}
	for key, original := range fields {
		t.Run(key, func(t *testing.T) {
			delete(fields, key)
			missing, _ := json.Marshal(fields)
			reject(t, missing, expectations())
			for _, wrong := range []string{`null`, `true`, `17`, `[]`, `{}`} {
				fields[key] = json.RawMessage(wrong)
				invalid, _ := json.Marshal(fields)
				reject(t, invalid, expectations())
			}
			fields[key] = original
			// Every member, including nullable ones, must reject duplicates.
			duplicate := []byte(strings.TrimSuffix(string(data), "}") + `,"` + key + `":` + string(original) + "}")
			reject(t, duplicate, expectations())
		})
	}
	for _, invalid := range []string{
		``, `null`, `[]`, `true`, `"record"`, `{`, string(data) + `{}`, string(data) + ` null`,
		strings.TrimSuffix(string(data), "}") + `,"unknown":null}`,
		strings.Replace(string(data), `"hostId":`, `"host\u0049d":"other","hostId":`, 1),
		strings.Replace(string(data), `"device":1`, `"device":1,"device":1`, 1),
		strings.Replace(string(data), `"inode":2`, `"inode":2,"extra":null`, 1),
		strings.Replace(string(data), `"inode":3`, `"inode":3,"inode":3`, 1),
		strings.Replace(string(data), `"inode":3`, `"inode":3,"extra":null`, 1),
		strings.Replace(string(data), `"device":1,`, "", 1),
		strings.Replace(string(data), `"inode":3,`, "", 1),
	} {
		reject(t, []byte(invalid), expectations())
	}
	for _, number := range []string{`0`, `-1`, `1.0`, `1e0`, `"1"`, `true`, `null`, `9007199254740992`} {
		for _, old := range []string{`"device":1`, `"inode":2`, `"inode":3`} {
			key := strings.Split(old, ":")[0]
			reject(t, []byte(strings.Replace(string(data), old, key+":"+number, 1)), expectations())
		}
	}
}

func TestDecodeEnforcesModeAndValueRules(t *testing.T) {
	for _, r := range []Registration{external(), bundled()} {
		data := string(encoded(t, r))
		for _, pair := range [][2]string{
			{`"mode":"` + r.Mode + `"`, `"mode":"none"`},
			{`"schema":"` + Schema + `"`, `"schema":"aid.catalogue-registration/2"`},
			{fixtureProducer, "pr_AAAAAAAAAAAAAAAAAAAAAB"},
			{fixtureHost, fixtureHost[:42] + "B"},
			{`"birth":"2025-03-01T10:00:00.123456789Z"`, `"birth":"2025-03-01T10:00:00.123456789+00:00"`},
			{`"stateDirectory":"` + fixtureState + `"`, `"stateDirectory":"/synthetic/../aid-state"`},
		} {
			reject(t, []byte(strings.ReplaceAll(data, pair[0], pair[1])), expectations())
		}
		if r.Mode == "external" {
			for _, pair := range [][2]string{
				{`"rootId":null`, `"rootId":"` + fixtureRoot + `"`},
				{`"workspaceRoot":null`, `"workspaceRoot":"/synthetic/workspace"`},
				{`"rootEvidence":null`, `"rootEvidence":{"device":1,"inode":3,"birth":"2025-03-01T10:00:00Z"}`},
			} {
				reject(t, []byte(strings.Replace(data, pair[0], pair[1], 1)), expectations())
			}
		} else {
			reject(t, []byte(strings.Replace(data, r.CatalogueDirectory, fixtureState+"/catalogue", 1)), expectations())
		}
	}
}

func TestUnicodeIsNeverRepairedByDecoding(t *testing.T) {
	base := string(encoded(t, external()))
	for _, suffix := range []string{"\xff", `\ud800`, `\udc00`, `\ud800x`, `\ud800\u0041`, `\ud800\ud800`, `\u0000`} {
		reject(t, []byte(strings.Replace(base, external().CatalogueDirectory, "/synthetic/"+suffix, 1)), expectations())
	}
	// A valid pair, literal Unicode, U+FFFD and an escaped literal backslash
	// are values, not malformed UTF-8 or unpaired surrogate replacements.
	for _, suffix := range []string{`\ud83d\ude80`, "🚀", "�", `\\ud800`} {
		data := []byte(strings.Replace(base, external().CatalogueDirectory, "/synthetic/"+suffix, 1))
		if _, _, err := Decode(data, expectations()); err != nil {
			t.Fatal("valid Unicode or escaped backslash refused", err)
		}
	}
}

func TestInputBoundOwnershipAndSafeErrors(t *testing.T) {
	data := encoded(t, bundled())
	first, digest, err := Decode(data, expectations())
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := Decode(data, expectations())
	if err != nil {
		t.Fatal(err)
	}
	*first.RootID = "changed"
	*first.WorkspaceRoot = "changed"
	first.RootEvidence.Inode = 99
	if *second.RootID != fixtureRoot || *second.WorkspaceRoot != "/synthetic/workspace" || second.RootEvidence.Inode != 3 {
		t.Fatal("decode results share pointers")
	}
	for i := range data {
		data[i] = '!'
	}
	if second.HostID != fixtureHost || second.CatalogueDirectory != bundled().CatalogueDirectory || len(digest) != 64 {
		t.Fatal("decode retained caller byte storage")
	}
	data = encoded(t, external())
	padded := append(append([]byte(nil), data...), []byte(strings.Repeat(" ", MaxBytes-len(data)))...)
	if _, _, err := Decode(padded, expectations()); err != nil {
		t.Fatal("exact byte boundary refused", err)
	}
	reject(t, append(padded, ' '), expectations())
	reject(t, []byte(strings.Replace(string(data), external().CatalogueDirectory, "/private-do-not-echo/../secret", 1)), expectations())
	e := expectations()
	e.StateDirectory = "/private-do-not-echo"
	reject(t, data, e)
	for _, r := range []Registration{{StateDirectory: "/private-do-not-echo"}, {HostID: "secret-metadata"}} {
		if err := Validate(r); err == nil || strings.Contains(err.Error(), "private-do-not-echo") || strings.Contains(err.Error(), "secret-metadata") {
			t.Fatal("value validation did not use safe errors")
		}
	}
}
