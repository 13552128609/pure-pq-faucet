package faucet

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math/bits"
	"strings"
	"sync"
	"time"
)

// PoW issues and checks hashcash challenges: the client must find a nonce
// (a decimal string) such that SHA-256(challenge + ":" + nonce) starts with
// Bits zero bits. A challenge is an HMAC-authenticated token bound to the
// recipient address with an expiry, so the server keeps no state for issued
// challenges; solved ones are remembered until they expire so each can be
// used once. The HMAC key is random per process: a restart invalidates
// outstanding challenges.
type PoW struct {
	Bits int
	TTL  time.Duration

	key  [32]byte
	mu   sync.Mutex
	used map[string]time.Time
	now  func() time.Time
}

func NewPoW(bits int, ttl time.Duration) *PoW {
	p := &PoW{Bits: bits, TTL: ttl, used: map[string]time.Time{}, now: time.Now}
	if _, err := rand.Read(p.key[:]); err != nil {
		panic(err)
	}
	return p
}

// token = base64url( expiry(8) | bits(1) | random(16) | addr(20) | mac(32) )
const powBody = 8 + 1 + 16 + 20

func (p *PoW) Issue(addr [20]byte) string {
	b := make([]byte, powBody, powBody+32)
	binary.BigEndian.PutUint64(b, uint64(p.now().Add(p.TTL).Unix()))
	b[8] = byte(p.Bits)
	rand.Read(b[9:25])
	copy(b[25:], addr[:])
	return base64.RawURLEncoding.EncodeToString(p.mac(b))
}

func (p *PoW) mac(b []byte) []byte {
	m := hmac.New(sha256.New, p.key[:])
	m.Write(b)
	return m.Sum(b)
}

var (
	ErrPoWInvalid  = errors.New("invalid or expired challenge; reload and try again")
	ErrPoWUsed     = errors.New("challenge already used")
	ErrPoWSolution = errors.New("proof of work does not meet the difficulty")
)

// Check verifies the challenge for addr and its solution, and marks it used.
func (p *PoW) Check(token string, addr [20]byte, nonce string) error {
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) != powBody+32 || !hmac.Equal(p.mac(append([]byte{}, b[:powBody]...)), b) {
		return ErrPoWInvalid
	}
	exp := time.Unix(int64(binary.BigEndian.Uint64(b)), 0)
	if p.now().After(exp) || [20]byte(b[25:45]) != addr {
		return ErrPoWInvalid
	}
	if len(nonce) == 0 || len(nonce) > 20 || strings.Trim(nonce, "0123456789") != "" {
		return ErrPoWSolution
	}
	h := sha256.Sum256([]byte(token + ":" + nonce))
	if leadingZeros(h[:]) < int(b[8]) {
		return ErrPoWSolution
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	for k, t := range p.used {
		if now.After(t) {
			delete(p.used, k)
		}
	}
	if _, ok := p.used[token]; ok {
		return ErrPoWUsed
	}
	p.used[token] = exp
	return nil
}

func leadingZeros(h []byte) int {
	n := 0
	for _, c := range h {
		if c != 0 {
			return n + bits.LeadingZeros8(c)
		}
		n += 8
	}
	return n
}
