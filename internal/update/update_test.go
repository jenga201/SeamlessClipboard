package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestSource(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	files := map[string][]byte{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	defer server.Close()
	source := Source{URL: server.URL, Key: public}
	publish := func(key ed25519.PrivateKey) {
		sum := sha256.Sum256([]byte("program"))
		m, _ := json.Marshal(Manifest{Version: "1.2.3", Files: map[string]File{
			"linux-amd64": {Name: "p", SHA256: hex.EncodeToString(sum[:])}}})
		files["/latest/download/"+ManifestName] = m
		files["/latest/download/"+SignatureName] = Sign(key, m)
		files["/download/v1.2.3/p"] = []byte("program")
	}
	ctx := context.Background()

	if _, err := source.Latest(ctx); err == nil {
		t.Error("no release must be an error")
	}
	publish(other)
	if _, err := source.Latest(ctx); err == nil {
		t.Error("a signature of another key was accepted")
	}
	publish(private)
	m, err := source.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "new")
	if err := source.Download(ctx, m, "linux-amd64", path); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "program" {
		t.Errorf("downloaded %q", b)
	}
	if err := source.Download(ctx, m, "plan9-arm", path); err == nil {
		t.Error("a missing system must be an error")
	}
	files["/download/v1.2.3/p"] = []byte("another program")
	if err := source.Download(ctx, m, "linux-amd64", path); err == nil {
		t.Error("a program with a wrong hash was accepted")
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the wrong program was not removed")
	}
	files["/latest/download/"+ManifestName] = append(files["/latest/download/"+ManifestName], ' ')
	if _, err := source.Latest(ctx); err == nil {
		t.Error("a changed manifest was accepted")
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.1.1", "0.1.0", true}, {"0.10.0", "0.9.9", true}, {"1.0.0", "0.9.9", true},
		{"0.1.0", "0.1.0", false}, {"0.1.0", "0.1.1", false}, {"0.9.9", "1.0.0", false},
		{"0.1.1", "dev", false}, {"dev", "0.1.0", false}, {"0.1", "0.0.1", false}, {"0.1.-1", "0.0.1", false},
	} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%s, %s) = %v", c.a, c.b, got)
		}
	}
}
