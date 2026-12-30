// Command release makes the signed update files of a release.
//
//	release -key <file> new-key          make a signing key
//	release -key <file> public-key       print the public half of the key
//	release -key <file> <version> <dir>  sign the programs in dir
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jenga201/SeamlessClipboard/internal/update"
)

// programs are the files of a release, by system.
var programs = map[string]string{
	"linux-amd64":   "seamless-clipboard-linux-amd64",
	"windows-amd64": "seamless-clipboard-windows-amd64.exe",
}

func main() {
	path := flag.String("key", "", "file with the signing key")
	flag.Parse()
	var err error
	switch {
	case *path != "" && flag.NArg() == 1 && flag.Arg(0) == "new-key":
		err = newKey(*path)
	case *path != "" && flag.NArg() == 1 && flag.Arg(0) == "public-key":
		var key ed25519.PrivateKey
		if key, err = loadKey(*path); err == nil {
			fmt.Println(base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
		}
	case *path != "" && flag.NArg() == 2:
		err = release(*path, flag.Arg(0), flag.Arg(1))
	default:
		err = errors.New("wrong arguments, see the source")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func newKey(path string) error {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, base64.StdEncoding.EncodeToString(private.Seed()))
	return errors.Join(err, f.Close())
}

func loadKey(path string) (ed25519.PrivateKey, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(text)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid signing key")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func release(path, version, dir string) error {
	if !update.Newer(version, "0.0.0") {
		return fmt.Errorf("invalid version %q", version)
	}
	key, err := loadKey(path)
	if err != nil {
		return err
	}
	m := update.Manifest{Version: version, Files: map[string]update.File{}}
	for system, name := range programs {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		m.Files[system] = update.File{Name: name, SHA256: hex.EncodeToString(sum[:])}
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, update.ManifestName), data, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, update.SignatureName), update.Sign(key, data), 0o644)
}
