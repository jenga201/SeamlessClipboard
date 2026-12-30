// Package update finds, checks and downloads new versions.
//
// A release has a manifest with the version and the hash of each program, and
// a signature of the manifest. The private key for it is not on the server
// that has the releases.
package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	ManifestName  = "update.json"
	SignatureName = "update.json.sig"

	maxManifest = 64 << 10
	maxProgram  = 200 << 20
	timeout     = 10 * time.Minute
)

// Manifest describes one release.
type Manifest struct {
	Version string          `json:"version"`
	Files   map[string]File `json:"files"` // by system, such as "linux-amd64"
}

// File is the program for one system.
type File struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// Source is the place with the releases.
type Source struct {
	URL string // such as https://github.com/owner/repository/releases
	Key ed25519.PublicKey
}

// ParseKey reads a public key.
func ParseKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("invalid public key")
	}
	return b, nil
}

// Sign gives the content of the signature file for a manifest.
func Sign(key ed25519.PrivateKey, manifest []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, manifest)) + "\n")
}

// Latest gets the newest release. The signature was checked.
func (s Source) Latest(ctx context.Context) (*Manifest, error) {
	data, err := s.get(ctx, "/latest/download/"+ManifestName)
	if err != nil {
		return nil, err
	}
	sig, err := s.get(ctx, "/latest/download/"+SignatureName)
	if err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || !ed25519.Verify(s.Key, data, raw) {
		return nil, errors.New("the release has a wrong signature")
	}
	m := &Manifest{}
	if err := json.Unmarshal(data, m); err != nil {
		return nil, err
	}
	if _, err := parse(m.Version); err != nil {
		return nil, err
	}
	return m, nil
}

func (s Source) get(ctx context.Context, path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	body, err := s.open(ctx, path)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	b, err := io.ReadAll(io.LimitReader(body, maxManifest+1))
	if err == nil && len(b) > maxManifest {
		err = fmt.Errorf("%s is too large", path)
	}
	return b, err
}

func (s Source) open(ctx context.Context, path string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL+path, nil)
	if err != nil {
		return nil, err
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if r.StatusCode != http.StatusOK {
		r.Body.Close()
		return nil, fmt.Errorf("%s: %s", s.URL+path, r.Status)
	}
	return r.Body, nil
}

// Download writes the program for a system to a new file, and checks it.
func (s Source) Download(ctx context.Context, m *Manifest, system, path string) (err error) {
	file, ok := m.Files[system]
	if !ok {
		return fmt.Errorf("version %s has no program for %s", m.Version, system)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	body, err := s.open(ctx, "/download/v"+m.Version+"/"+file.Name)
	if err != nil {
		return err
	}
	defer body.Close()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	defer func() {
		if err = errors.Join(err, f.Close()); err != nil {
			os.Remove(path)
		}
	}()
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(body, maxProgram)); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != file.SHA256 {
		return errors.New("the downloaded program has a wrong hash")
	}
	return f.Sync()
}

// Newer tells if version a comes after b. It is false if one is not a release.
func Newer(a, b string) bool {
	x, errx := parse(a)
	y, erry := parse(b)
	if errx != nil || erry != nil {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func parse(version string) (v [3]int, err error) {
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return v, fmt.Errorf("invalid version %q", version)
	}
	for i, p := range parts {
		if v[i], err = strconv.Atoi(p); err != nil || v[i] < 0 {
			return v, fmt.Errorf("invalid version %q", version)
		}
	}
	return v, nil
}
