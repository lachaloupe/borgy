// Package identity has a machine's key, which says who it is to others: the name that it gives itself proves nothing.
package identity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"strings"
	"time"
)

// prefix is before a key's fingerprint, as SSH writes them.
const prefix = "SHA256:"

// Identity is a machine's.
type Identity struct {
	// Key is the fingerprint of its public key.
	Key  string
	cert tls.Certificate
}

// Load reads the private key in the file path, which it makes if there is none.
func Load(path string) (*Identity, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		data, err = create(path)
	}
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("%s isn't a private key", path)
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// TLS takes a certificate, but only its key counts.
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "borgy"},
		NotBefore:    time.Unix(0, 0),
		NotAfter:     time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &Identity{Key: fingerprint(cert), cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}}, nil
}

// create makes a key of a kind that any curl knows, as curl gets borgy from a leader.
func create(path string) ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(path+".tmp", data, 0o600); err != nil {
		return nil, err
	}
	return data, os.Rename(path+".tmp", path)
}

func fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return prefix + base64.RawStdEncoding.EncodeToString(sum[:])
}

// CurlPin is a key as curl's --pinnedpubkey takes it.
func CurlPin(key string) string { return "sha256//" + strings.TrimPrefix(key, prefix) + "=" }

// CheckKey says if key isn't a key's fingerprint.
func CheckKey(key string) error {
	sum, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(key, prefix))
	if !strings.HasPrefix(key, prefix) || err != nil || len(sum) != sha256.Size {
		return fmt.Errorf("%q isn't a key such as %s…", key, prefix)
	}
	return nil
}

// Server is how to listen, to machines that show their keys and to others.
func (i *Identity) Server() *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{i.cert},
		ClientAuth:   tls.RequestClientCert,
		NextProtos:   []string{"http/1.1"},
	}
}

// Client is how to connect to the machine that has key, and no other.
func (i *Identity) Client(key string) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{i.cert},
		// No authority signs the certificates: VerifyConnection checks the key instead.
		InsecureSkipVerify: true,
		VerifyConnection: func(s tls.ConnectionState) error {
			if got := Peer(&s); got != key {
				return fmt.Errorf("it isn't the machine it should be: its key is %s, and not %s", got, key)
			}
			return nil
		},
	}
}

// Peer returns the key of the machine at the other end, which TLS checked that it has, or nothing if it showed none.
func Peer(s *tls.ConnectionState) string {
	if s == nil || len(s.PeerCertificates) == 0 {
		return ""
	}
	return fingerprint(s.PeerCertificates[0])
}
