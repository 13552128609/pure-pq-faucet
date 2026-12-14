package faucet

import (
	"crypto/sha256"
	"net"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestLimiterAddressAndIP(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	path := filepath.Join(t.TempDir(), "state.json")
	l, _ := NewLimiter(time.Hour, 2, path)
	l.now = func() time.Time { return now }

	r1, err := l.Reserve("0xa", "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Reserve("0xa", "5.6.7.8"); err == nil {
		t.Fatal("same address twice allowed")
	}
	r2, err := l.Reserve("0xb", "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Reserve("0xc", "1.2.3.4"); err == nil {
		t.Fatal("third claim from one IP allowed")
	}
	// A failed send gives the quota back.
	r2.Release()
	r3, err := l.Reserve("0xc", "1.2.3.4")
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	if err := r1.Commit(); err != nil {
		t.Fatal(err)
	}
	r3.Commit()

	// Survives a restart.
	l2, err := NewLimiter(time.Hour, 2, path)
	if err != nil {
		t.Fatal(err)
	}
	l2.now = func() time.Time { return now.Add(30 * time.Minute) }
	if _, err := l2.Reserve("0xa", "9.9.9.9"); err == nil {
		t.Fatal("restart forgot the address")
	}
	if _, err := l2.Reserve("0xd", "1.2.3.4"); err == nil {
		t.Fatal("restart forgot the IP")
	}
	// And expires.
	l2.now = func() time.Time { return now.Add(61 * time.Minute) }
	if _, err := l2.Reserve("0xa", "1.2.3.4"); err != nil {
		t.Fatalf("after cooldown: %v", err)
	}
}

func TestIPKeyGroupsIPv6Slash64(t *testing.T) {
	a := IPKey(net.ParseIP("2001:db8:1:2:aaaa::1"))
	b := IPKey(net.ParseIP("2001:db8:1:2:bbbb::9"))
	c := IPKey(net.ParseIP("2001:db8:1:3::1"))
	if a != b || a == c {
		t.Fatalf("%s %s %s", a, b, c)
	}
	if IPKey(net.ParseIP("::ffff:1.2.3.4")) != "1.2.3.4" {
		t.Fatal("v4-mapped")
	}
}

func solveForTest(tok string, bits int) string {
	for n := 0; ; n++ {
		s := strconv.Itoa(n)
		h := sha256.Sum256([]byte(tok + ":" + s))
		if leadingZeros(h[:]) >= bits {
			return s
		}
	}
}

func TestPoW(t *testing.T) {
	p := NewPoW(12, time.Minute)
	addr := [20]byte{1}
	tok := p.Issue(addr)
	n := solveForTest(tok, 12)
	if err := p.Check(tok, [20]byte{2}, n); err != ErrPoWInvalid {
		t.Fatalf("other address: %v", err)
	}
	if err := p.Check(tok, addr, n); err != nil {
		t.Fatal(err)
	}
	if err := p.Check(tok, addr, n); err != ErrPoWUsed {
		t.Fatalf("reuse: %v", err)
	}
	// Tampered difficulty byte breaks the MAC.
	tok2 := p.Issue(addr)
	b := []byte(tok2)
	b[12] ^= 1
	if err := p.Check(string(b), addr, "0"); err != ErrPoWInvalid {
		t.Fatalf("tampered: %v", err)
	}
	// Expired.
	p.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if err := p.Check(tok2, addr, solveForTest(tok2, 12)); err != ErrPoWInvalid {
		t.Fatalf("expired: %v", err)
	}
}

func TestClientIP(t *testing.T) {
	_, lo, _ := net.ParseCIDR("127.0.0.1/32")
	s := &Server{cfg: Config{TrustedProxies: []*net.IPNet{lo}}}
	req := func(remote string, xff ...string) string {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		return s.clientIP(r).String()
	}
	if got := req("8.8.8.8:1", "1.1.1.1"); got != "8.8.8.8" {
		t.Fatalf("untrusted peer's header used: %s", got)
	}
	// Client forged the first entry; the proxy appended the real address.
	if got := req("127.0.0.1:1", "6.6.6.6, 9.9.9.9"); got != "9.9.9.9" {
		t.Fatalf("got %s", got)
	}
	if got := req("127.0.0.1:1"); got != "127.0.0.1" {
		t.Fatalf("got %s", got)
	}
}

func TestIsLocal(t *testing.T) {
	s := &Server{cfg: Config{UnlimitedLocal: true}}
	req := func(remote string, hdr ...string) bool {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		return s.isLocal(r)
	}
	if !req("127.0.0.1:5000") || !req("[::1]:5000") {
		t.Fatal("loopback not local")
	}
	if req("192.168.1.9:5000") || req("8.8.8.8:5000") {
		t.Fatal("remote treated as local")
	}
	for _, h := range []string{"X-Forwarded-For", "Forwarded", "X-Real-IP", "Via", "X-Forwarded-Host"} {
		if req("127.0.0.1:5000", h, "1.2.3.4") {
			t.Fatalf("proxied request (%s) treated as local", h)
		}
	}
	s.cfg.UnlimitedLocal = false
	if req("127.0.0.1:5000") {
		t.Fatal("local treated as unlimited with the option off")
	}
}
