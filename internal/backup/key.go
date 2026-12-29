package backup

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"strings"

	"filippo.io/age"
)

// The passphrase and the key of the storage lie in the database, encrypted for
// a key that only the backup service has. The panel, which can be reached from
// outside and can read the finished files, can set them but not read them.

// openKey reads the service's key and makes one at the first start.
func openKey(path string) (*age.X25519Identity, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		k, err := age.GenerateX25519Identity()
		if err != nil {
			return nil, err
		}
		return k, os.WriteFile(path, []byte(k.String()+"\n"), 0o600)
	}
	if err != nil {
		return nil, err
	}
	return age.ParseX25519Identity(strings.TrimSpace(string(b)))
}

// Seal encrypts secret for the service with this public key.
func Seal(recipient, secret string) (string, error) {
	r, err := age.ParseX25519Recipient(recipient)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	w, err := age.Encrypt(&out, r)
	if err != nil {
		return "", err
	}
	if _, err := io.WriteString(w, secret); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(out.Bytes()), nil
}

func (s *Service) open(sealed string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err == nil {
		var r io.Reader
		if r, err = age.Decrypt(bytes.NewReader(b), s.key); err == nil {
			if b, err = io.ReadAll(io.LimitReader(r, 1<<16)); err == nil {
				return string(b), nil
			}
		}
	}
	return "", errors.New("the stored passphrase or key cannot be read, enter it again")
}
