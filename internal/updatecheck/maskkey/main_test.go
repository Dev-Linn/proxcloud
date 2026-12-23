package main

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A program that is built with the generated file signs with the key, and the key is not in the program as text or bytes.
// docker.yml looks through the published image the same way (.github/scripts/update_check_key.py).
func TestTheKeyIsInTheProgramAndCannotBeRead(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, content []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// 0x00 and equal bytes are the ones a weak mask would show.
	key := append(bytes.Repeat([]byte{0}, 8), bytes.Repeat([]byte{0xa5, 0x5a, 0x17}, 8)...)
	first, second := source(key), source(key)
	if bytes.Equal(first, second) {
		t.Error("two builds have the same bytes")
	}
	// Both files exist in the overlay only: the main package has to be inside the module to import an internal one.
	overlay, _ := json.Marshal(map[string]map[string]string{"Replace": {
		filepath.Join(root, "internal/updatecheck/key_release.go"): write("key.go", first),
		filepath.Join(root, "internal/updatecheck/showkey/main.go"): write("main.go", []byte(`package main

import (
	"os"

	"github.com/mutex-solutions/proxcloud/internal/updatecheck"
)

func main() {
	c := updatecheck.New(nil, "on", "helm", nil)
	println(c.Endpoint)
	_, _ = os.Stdout.Write(c.Key())
}
`)),
	}})
	program := filepath.Join(dir, "showkey")
	build := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-overlay", write("overlay.json", overlay), "-o", program, "./internal/updatecheck/showkey")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got, err := exec.Command(program).Output(); err != nil || !bytes.Equal(got, key) {
		t.Fatalf("the program has the key %x (%v), want %x", got, err, key)
	}
	binary, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(binary, []byte("https://updates.mutex.solutions/v1/proxcloud/check")) {
		t.Fatal("the search does not find what is there")
	}
	for _, form := range [][]byte{key[8:], []byte(hex.EncodeToString(key)), []byte(base64.RawStdEncoding.EncodeToString(key))} {
		if bytes.Contains(binary, form) {
			t.Errorf("the program holds the key as %q", form)
		}
	}
}
