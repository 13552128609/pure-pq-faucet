package faucet

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Limiter enforces the claim quotas: one claim per recipient address per
// Cooldown, and at most IPClaims claims per client IP (IPv6 per /64) per
// Cooldown. A claim is reserved before the transfer is signed so concurrent
// requests cannot both pass, then committed (persisted) or released.
//
// State is written to Path after every committed claim, so a restart does
// not hand out a second round.
type Limiter struct {
	Cooldown time.Duration
	IPClaims int
	Path     string // "" = in memory only

	mu    sync.Mutex
	addrs map[string]time.Time   // address -> last claim
	ips   map[string][]time.Time // ip key -> recent claims
	now   func() time.Time
}

type limiterState struct {
	Addrs map[string]int64   `json:"addrs"`
	IPs   map[string][]int64 `json:"ips"`
}

// ErrLimited carries how long until the next claim is allowed.
type ErrLimited struct {
	What  string // "address" or "ip"
	Retry time.Duration
	Asset string // what was claimed, for the message; "" = coins
}

func (e *ErrLimited) Error() string {
	a := e.Asset
	if a == "" {
		a = "coins"
	}
	return fmt.Sprintf("this %s already received %s; try again in %s", e.What, a, human(e.Retry))
}

func human(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	if m < 1 {
		return "a minute"
	}
	h, m := m/60, m%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d min", m)
	case m == 0:
		return fmt.Sprintf("%d h", h)
	}
	return fmt.Sprintf("%d h %d min", h, m)
}

func NewLimiter(cooldown time.Duration, ipClaims int, path string) (*Limiter, error) {
	l := &Limiter{Cooldown: cooldown, IPClaims: ipClaims, Path: path,
		addrs: map[string]time.Time{}, ips: map[string][]time.Time{}, now: time.Now}
	if path == "" {
		return l, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	var st limiterState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for k, v := range st.Addrs {
		l.addrs[k] = time.Unix(v, 0)
	}
	for k, vs := range st.IPs {
		for _, v := range vs {
			l.ips[k] = append(l.ips[k], time.Unix(v, 0))
		}
	}
	l.prune()
	return l, nil
}

// IPKey groups IPv6 clients by /64 (one host usually owns the whole prefix).
func IPKey(ip net.IP) string {
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// Reservation is a pending claim; call Commit or Release exactly once.
type Reservation struct {
	l    *Limiter
	addr string
	ip   string
	at   time.Time
	prev time.Time // previous address entry, restored on Release
	had  bool
}

// Reserve checks both quotas and, if they pass, records the claim.
func (l *Limiter) Reserve(addr, ip string) (*Reservation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if t, ok := l.addrs[addr]; ok && now.Sub(t) < l.Cooldown {
		return nil, &ErrLimited{What: "address", Retry: l.Cooldown - now.Sub(t)}
	}
	if l.IPClaims > 0 {
		recent := l.recentLocked(ip, now)
		if len(recent) >= l.IPClaims {
			return nil, &ErrLimited{What: "IP", Retry: l.Cooldown - now.Sub(recent[0])}
		}
	}
	r := &Reservation{l: l, addr: addr, ip: ip, at: now}
	r.prev, r.had = l.addrs[addr]
	l.addrs[addr] = now
	l.ips[ip] = append(l.recentLocked(ip, now), now)
	return r, nil
}

func (l *Limiter) recentLocked(ip string, now time.Time) []time.Time {
	var out []time.Time
	for _, t := range l.ips[ip] {
		if now.Sub(t) < l.Cooldown {
			out = append(out, t)
		}
	}
	return out
}

// Release undoes a reservation whose transfer was not sent.
func (r *Reservation) Release() {
	l := r.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if r.had {
		l.addrs[r.addr] = r.prev
	} else if l.addrs[r.addr].Equal(r.at) {
		delete(l.addrs, r.addr)
	}
	ts := l.ips[r.ip]
	for i, t := range ts {
		if t.Equal(r.at) {
			l.ips[r.ip] = append(ts[:i:i], ts[i+1:]...)
			break
		}
	}
	if len(l.ips[r.ip]) == 0 {
		delete(l.ips, r.ip)
	}
}

// Commit persists the claim.
func (r *Reservation) Commit() error {
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	return r.l.saveLocked()
}

func (l *Limiter) prune() {
	now := l.now()
	for k, t := range l.addrs {
		if now.Sub(t) >= l.Cooldown {
			delete(l.addrs, k)
		}
	}
	for k := range l.ips {
		if r := l.recentLocked(k, now); len(r) > 0 {
			l.ips[k] = r
		} else {
			delete(l.ips, k)
		}
	}
}

func (l *Limiter) saveLocked() error {
	if l.Path == "" {
		return nil
	}
	l.prune()
	st := limiterState{Addrs: map[string]int64{}, IPs: map[string][]int64{}}
	for k, t := range l.addrs {
		st.Addrs[k] = t.Unix()
	}
	for k, ts := range l.ips {
		for _, t := range ts {
			st.IPs[k] = append(st.IPs[k], t.Unix())
		}
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(l.Path), ".faucet-state-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), l.Path)
}
