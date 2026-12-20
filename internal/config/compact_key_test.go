package config

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// exampleSpelled is the example configuration with its 4 vCPU profile under
// key, whichever spelling the file itself uses.
func exampleSpelled(t *testing.T, key string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("../../config/fleet.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	burst := doc["macosBurst"].(map[string]any)
	for _, spelling := range []string{"compact", "maestro"} {
		if profile, ok := burst[spelling]; ok {
			delete(burst, spelling)
			burst[key] = profile
		}
	}
	return doc
}

func decodeDoc(t *testing.T, doc map[string]any) (Config, error) {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return Decode(bytes.NewReader(raw))
}

// A node's file still on `maestro` keeps working until its first guarded write
// moves it, so either spelling decodes as the same profile (ADR 0091).
func TestCompactKeyDecodesLikeTheMaestroKey(t *testing.T) {
	want, err := decodeDoc(t, exampleSpelled(t, "maestro"))
	if err != nil {
		t.Fatalf("decode the maestro spelling: %v", err)
	}
	got, err := decodeDoc(t, exampleSpelled(t, "compact"))
	if err != nil {
		t.Fatalf("decode the compact spelling: %v", err)
	}
	if !reflect.DeepEqual(got.MacOS.Compact, want.MacOS.Compact) {
		t.Fatalf("compact decoded as %+v, want %+v", got.MacOS.Compact, want.MacOS.Compact)
	}
	// fleet.v1 keeps the key `maestro` until a fleet.v2, so a spelling-only rename
	// moves no node's policy digest.
	if published := ProjectPolicy(got).CanonicalJSON(); !bytes.Contains(published, []byte(`"maestro":`)) {
		t.Fatalf("the published policy no longer names the fleet.v1 key maestro: %s", published)
	}
}

// Two spellings in one file could disagree, and neither may silently win.
func TestBothProfileKeysFailClosed(t *testing.T) {
	doc := exampleSpelled(t, "compact")
	burst := doc["macosBurst"].(map[string]any)
	burst["maestro"] = burst["compact"]
	if _, err := decodeDoc(t, doc); err == nil || !strings.Contains(err.Error(), "names both compact and maestro") {
		t.Fatalf("a file naming both keys must fail closed, got %v", err)
	}
}

// A file still on the old key is migrated by its first guarded write and reads
// back as the same profile, so the write changes the spelling and nothing else.
func TestAMaestroFileReencodesAsTheSameCompactProfile(t *testing.T) {
	before, err := decodeDoc(t, exampleSpelled(t, "maestro"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Encode(&out, before); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"compact":`)) || bytes.Contains(out.Bytes(), []byte(`"maestro":`)) {
		t.Fatalf("a guarded write must move the file to the compact key:\n%s", out.Bytes())
	}
	after, err := Decode(&out)
	if err != nil {
		t.Fatalf("decode the re-encoded file: %v", err)
	}
	if !reflect.DeepEqual(after.MacOS.Compact, before.MacOS.Compact) {
		t.Fatalf("compact re-encoded as %+v, want %+v", after.MacOS.Compact, before.MacOS.Compact)
	}
}
