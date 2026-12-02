package drafts

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
)

// sealLabel is the HKDF-SHA256 info label that derives the drafts' sealing
// key from the MFA master key (MFA_ENCRYPTION_KEY): its own key, so a draft never
// opens under a TOTP key and the other way round.
const sealLabel = "mhai-draft-seal-v1"

// minMasterLen is the shortest master key accepted (as auth's).
const minMasterLen = 32

var (
	errNoKey = errors.New("drafts: no sealing key")
	errOpen  = errors.New("drafts: the draft doesn't open")
)

// sealer seals and opens drafts with AES-256-GCM. It never prints.
type sealer struct{ aead cipher.AEAD }

func newSealer(master []byte) (*sealer, error) {
	if len(master) < minMasterLen {
		return nil, errNoKey
	}
	k, err := hkdf.Key(sha256.New, master, nil, sealLabel, 32)
	if err != nil {
		return nil, errNoKey
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, errNoKey
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errNoKey
	}
	return &sealer{aead: aead}, nil
}

func (sealer) String() string       { return "drafts.sealer{redacted}" }
func (sealer) GoString() string     { return "drafts.sealer{redacted}" }
func (sealer) LogValue() slog.Value { return slog.StringValue("redacted") }

// Format covers every verb (%x and %d too).
func (s sealer) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(s.String())) }

// aad binds a sealed draft to its row: a body copied into another user's
// or another hospital's row doesn't open.
func aad(hospital, user uuid.UUID) []byte {
	out := []byte("user_drafts.body_enc|")
	out = append(out, hospital[:]...)
	out = append(out, '|')
	return append(out, user[:]...)
}

// seal is nonce (12 bytes) || ciphertext || tag.
func (s *sealer) seal(hospital, user uuid.UUID, pt []byte) ([]byte, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, errors.New("drafts: no randomness")
	}
	return s.aead.Seal(nonce, nonce, pt, aad(hospital, user)), nil
}

func (s *sealer) open(hospital, user uuid.UUID, ct []byte) ([]byte, error) {
	n := s.aead.NonceSize()
	if len(ct) < n+s.aead.Overhead() {
		return nil, errOpen
	}
	pt, err := s.aead.Open(nil, ct[:n], ct[n:], aad(hospital, user))
	if err != nil {
		return nil, errOpen
	}
	return pt, nil
}
