package signing

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Source reads key material by file name ("mandate.key", "agent.pub", "apikeys.json").
type Source interface {
	Read(name string) ([]byte, error)
}

// DirSource reads files from a directory (Docker volume, local dev).
type DirSource string

// Read returns the file contents.
func (d DirSource) Read(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(string(d), name)) //nolint:gosec // operator-configured path
}

// EnvBundleVar holds all key files as one JSON object {"mandate.key": "...", ...} (serverless).
const EnvBundleVar = "KARINA_KEYS_JSON"

// MapSource serves key files from memory.
type MapSource map[string]string

// Read returns the named entry.
func (m MapSource) Read(name string) ([]byte, error) {
	v, ok := m[name]
	if !ok {
		return nil, fmt.Errorf("signing: %s not in %s", name, EnvBundleVar)
	}
	return []byte(v), nil
}

// SourceFromEnv returns the env bundle when KARINA_KEYS_JSON is set, else the directory.
func SourceFromEnv(dir string) (Source, error) {
	raw := strings.TrimSpace(os.Getenv(EnvBundleVar))
	if raw == "" {
		return DirSource(dir), nil
	}
	m := MapSource{}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, fmt.Errorf("signing: %s is not a JSON object of strings: %w", EnvBundleVar, err)
	}
	return m, nil
}

// BundleFromDir packs a keys directory into the JSON bundle for KARINA_KEYS_JSON.
func BundleFromDir(dir string, names []string) ([]byte, error) {
	m := map[string]string{}
	for _, n := range names {
		b, err := DirSource(dir).Read(n)
		if err != nil {
			return nil, err
		}
		m[n] = strings.TrimSpace(string(b))
	}
	return json.Marshal(m)
}

// LoadPrivateFrom reads <name>.key from a source.
func LoadPrivateFrom(src Source, name, purpose string) (Key, error) {
	raw, err := src.Read(name + ".key")
	if err != nil {
		return Key{}, err
	}
	seed, err := b64.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return Key{}, err
	}
	return FromSeed(purpose, seed)
}

// LoadPublicFrom reads <name>.pub from a source.
func LoadPublicFrom(src Source, name, purpose string) (Key, error) {
	raw, err := src.Read(name + ".pub")
	if err != nil {
		return Key{}, err
	}
	pub, err := b64.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return Key{}, err
	}
	return PublicOnly(purpose, pub)
}
