package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/itsFuzzyDev/fastconnect/internal/fsutil"
)

// FileName is the name of the identity file in a state directory.
const FileName = "identity.pem"

// Identity holds an Ed25519 key pair, its self-signed certificate and the
// certificate's fingerprint.
type Identity struct {
	Cert        tls.Certificate
	Fingerprint string
}

// PinMismatchError reports that the peer did not present the expected certificate.
type PinMismatchError struct {
	Got  string
	Want string
}

// Error reports the expected and received fingerprints.
func (e *PinMismatchError) Error() string {
	return fmt.Sprintf("environment certificate fingerprint mismatch: got %s, want %s", e.Got, e.Want)
}

// Fingerprint returns the lowercase hex SHA-256 of a certificate's DER bytes.
func Fingerprint(certDER []byte) string {
	sum := sha256.Sum256(certDER)
	return hex.EncodeToString(sum[:])
}

// ValidFingerprint reports whether fp is 64 lowercase hex characters.
func ValidFingerprint(fp string) bool {
	if len(fp) != 64 || strings.ToLower(fp) != fp {
		return false
	}
	_, err := hex.DecodeString(fp)
	return err == nil
}

func generate(label string) (*Identity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: label},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &Identity{
		Cert: tls.Certificate{
			Certificate: [][]byte{der},
			PrivateKey:  priv,
			Leaf:        leaf,
		},
		Fingerprint: Fingerprint(der),
	}, nil
}

func encode(id *Identity) ([]byte, error) {
	keyDER, err := x509.MarshalPKCS8PrivateKey(id.Cert.PrivateKey)
	if err != nil {
		return nil, err
	}
	var out []byte
	out = append(out, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})...)
	for _, der := range id.Cert.Certificate {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	return out, nil
}

func decode(data []byte) (*Identity, error) {
	var certPEM, keyPEM []byte
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		switch block.Type {
		case "CERTIFICATE":
			certPEM = append(certPEM, pem.EncodeToMemory(block)...)
		case "PRIVATE KEY":
			keyPEM = append(keyPEM, pem.EncodeToMemory(block)...)
		}
	}
	if len(certPEM) == 0 || len(keyPEM) == 0 {
		return nil, errors.New("identity: file is missing its certificate or private key")
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	if len(cert.Certificate) != 1 {
		return nil, errors.New("identity: expected exactly one certificate")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	cert.Leaf = leaf
	return &Identity{Cert: cert, Fingerprint: Fingerprint(cert.Certificate[0])}, nil
}

// LoadOrCreate reads the identity in dir, creating and persisting one if absent.
func LoadOrCreate(dir, label string) (*Identity, error) {
	path := filepath.Join(dir, FileName)
	data, ok, err := fsutil.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if ok {
		return decode(data)
	}
	id, err := generate(label)
	if err != nil {
		return nil, err
	}
	data, err = encode(id)
	if err != nil {
		return nil, err
	}
	if err := fsutil.WriteFile(path, data, 0o600); err != nil {
		return nil, err
	}
	return id, nil
}

// Load reads an existing identity. It returns os.ErrNotExist when there is none.
func Load(dir string) (*Identity, error) {
	path := filepath.Join(dir, FileName)
	data, ok, err := fsutil.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, os.ErrNotExist
	}
	return decode(data)
}

// ServerConfig asks for a client certificate and accepts any self-signed one.
// The hub decides which devices may connect; the environment only needs proof that
// the peer holds a key, and can record the peer fingerprint from the handshake.
func (id *Identity) ServerConfig() *tls.Config {
	return &tls.Config{
		Certificates:     []tls.Certificate{id.Cert},
		MinVersion:       tls.VersionTLS13,
		MaxVersion:       tls.VersionTLS13,
		CurvePreferences: PQCurvePreferences(),
		ClientAuth:       tls.RequireAnyClientCert,
	}
}

// ClientConfig verifies the environment by exact certificate fingerprint only.
func (id *Identity) ClientConfig(expectedFingerprint string) (*tls.Config, error) {
	if !ValidFingerprint(expectedFingerprint) {
		return nil, errors.New("identity: invalid pinned fingerprint")
	}
	want, err := hex.DecodeString(expectedFingerprint)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		Certificates:     []tls.Certificate{id.Cert},
		MinVersion:       tls.VersionTLS13,
		MaxVersion:       tls.VersionTLS13,
		CurvePreferences: PQCurvePreferences(),
		// There is no CA to check. VerifyPeerCertificate does the pin check.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) != 1 {
				return fmt.Errorf("identity: environment presented %d certificates, want 1", len(rawCerts))
			}
			sum := sha256.Sum256(rawCerts[0])
			if subtle.ConstantTimeCompare(sum[:], want) != 1 {
				return &PinMismatchError{Got: Fingerprint(rawCerts[0]), Want: expectedFingerprint}
			}
			return nil
		},
	}, nil
}

// PeerFingerprint returns the fingerprint of the certificate presented on conn.
func PeerFingerprint(conn *tls.ConnectionState) (string, error) {
	if conn == nil || len(conn.PeerCertificates) == 0 {
		return "", errors.New("identity: peer presented no certificate")
	}
	return Fingerprint(conn.PeerCertificates[0].Raw), nil
}
