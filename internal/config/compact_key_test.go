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
}

// Two spellings in one file could disagree, and neither may silently win.
func TestBothProfileKeysFailClosed(t *testing.T) {
	doc := exampleSpelled(t, "compact")
	burst := doc["macosBurst"].(map[string]any)
	burst["maestro"] = burst["compact"]
	if _, err := decodeDoc(t, doc); err == nil || !strings.Contains(err.Error(), "compact") {
		t.Fatalf("a file naming both keys must fail closed, got %v", err)
	}
}

// `scale-sets provision --write` and `scale-sets recreate` re-encode a live file.
// Every release in rollback reach on every running node now reads `compact`
// (v0.1.855 added the read; ADR 0091, amendment 2026-12-20), so a write moves the
// file to the new key instead of reverting an operator's rename to the old one.
func TestEncodeWritesTheCompactKey(t *testing.T) {
	cfg, err := decodeDoc(t, exampleSpelled(t, "maestro"))
	if err != nil {
		t.Fatal(err)
	}
	burst := encodedBurst(t, cfg)
	if _, ok := burst["compact"]; !ok {
		t.Error("encode did not write the compact key")
	}
	if _, ok := burst["maestro"]; ok {
		t.Error("encode still writes the maestro key, and a file naming both fails closed")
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
	after, err := Decode(&out)
	if err != nil {
		t.Fatalf("decode the re-encoded file: %v", err)
	}
	if !reflect.DeepEqual(after.MacOS.Compact, before.MacOS.Compact) {
		t.Fatalf("compact re-encoded as %+v, want %+v", after.MacOS.Compact, before.MacOS.Compact)
	}
}

func encodedBurst(t *testing.T, cfg Config) map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := Encode(&out, cfg); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	return doc["macosBurst"].(map[string]any)
}
