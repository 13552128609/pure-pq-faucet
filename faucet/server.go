package faucet

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/wanchain/pure-pq-chain/client"
	"github.com/wanchain/pure-pq-chain/core/types"
)

//go:embed web
var webFS embed.FS

type Config struct {
	Network         string
	ChainID         *big.Int
	Amount          *big.Int // per claim, wei
	MaxRecipientBal *big.Int // refuse when the recipient already holds this much; nil = no limit
	Reserve         *big.Int // stop paying when the faucet would drop below this
	Explorer        string   // base URL, e.g. https://explorer.example; "" = no links
	TrustedProxies  []*net.IPNet
	Token           *Token // optional ERC-20 also handed out; nil = coin only
	UnlimitedLocal  bool   // requests from this machine skip PoW, cooldowns and the recipient balance cap
}

type Server struct {
	cfg     Config
	c       *client.Client
	from    common.Address
	sender  *Sender
	limiter *Limiter
	tokLim  *Limiter // token claims have their own cooldowns
	pow     *PoW

	balMu sync.Mutex
	bal   *big.Int
	balAt time.Time
	head  uint64

	tokBal   *big.Int
	tokBalAt time.Time

	page []byte
}

// NewServer builds the faucet. tokenLimiter is required when cfg.Token is set.
func NewServer(cfg Config, c *client.Client, from common.Address, sender *Sender, limiter, tokenLimiter *Limiter, pow *PoW) *Server {
	page, err := webFS.ReadFile("web/index.html")
	if err != nil {
		panic(err)
	}
	if cfg.Token != nil && tokenLimiter == nil {
		panic("faucet: token configured without a token limiter")
	}
	return &Server{cfg: cfg, c: c, from: from, sender: sender, limiter: limiter, tokLim: tokenLimiter, pow: pow, page: page}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	mux.HandleFunc("GET /{$}", s.index)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /api/info", s.info)
	mux.HandleFunc("GET /api/challenge", s.challenge)
	mux.HandleFunc("POST /api/claim", s.claim)
	mux.HandleFunc("GET /api/tx/{hash}", s.txStatus)
	mux.HandleFunc("GET /healthz", s.health)
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		h.ServeHTTP(w, r)
	})
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(s.page)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// balance returns the faucet balance and chain head, cached for a few seconds.
func (s *Server) balance(ctx context.Context, fresh bool) (*big.Int, uint64, error) {
	s.balMu.Lock()
	defer s.balMu.Unlock()
	if !fresh && s.bal != nil && time.Since(s.balAt) < 5*time.Second {
		return s.bal, s.head, nil
	}
	bal, err := s.c.Balance(ctx, s.from)
	if err != nil {
		return nil, 0, err
	}
	head, err := s.c.BlockNumber(ctx)
	if err != nil {
		return nil, 0, err
	}
	s.bal, s.head, s.balAt = bal, head, time.Now()
	return bal, head, nil
}

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	out := map[string]any{
		"network":      s.cfg.Network,
		"chainId":      s.cfg.ChainID.String(),
		"address":      s.from.Hex(),
		"amount":       client.FormatCoin(s.cfg.Amount),
		"cooldownSecs": int64(s.limiter.Cooldown / time.Second),
		"ipClaims":     s.limiter.IPClaims,
		"powBits":      s.pow.Bits,
		"unlimited":    false,
		"explorer":     s.cfg.Explorer,
		"symbol":       "PQC",
	}
	if s.isLocal(r) {
		out["unlimited"] = true
		out["powBits"] = 0
	}
	if s.cfg.MaxRecipientBal != nil {
		out["maxRecipientBalance"] = client.FormatCoin(s.cfg.MaxRecipientBal)
	}
	bal, head, err := s.balance(ctx, false)
	if err != nil {
		log.Printf("info: %v", err)
		out["nodeError"] = "node unreachable"
	} else {
		out["balance"] = client.FormatCoin(bal)
		out["blockNumber"] = head
		out["empty"] = bal.Cmp(s.needed()) < 0
	}
	if t := s.cfg.Token; t != nil {
		ti := map[string]any{
			"address":  t.Address.Hex(),
			"symbol":   t.Symbol,
			"decimals": t.Decimals,
			"amount":   t.Format(t.Amount),
		}
		if t.MaxRecipientBal != nil {
			ti["maxRecipientBalance"] = t.Format(t.MaxRecipientBal)
		}
		if tb, err := s.tokenBalance(ctx, false); err != nil {
			log.Printf("info: token balance: %v", err)
		} else {
			ti["balance"] = t.Format(tb)
			// Gas is paid in PQC, so the token side is empty without it too.
			ti["empty"] = tb.Cmp(t.Amount) < 0 || bal == nil || bal.Cmp(s.feeNeeded()) < 0
		}
		out["token"] = ti
	}
	writeJSON(w, http.StatusOK, out)
}

// needed is the PQC balance a coin claim requires.
func (s *Server) needed() *big.Int {
	return new(big.Int).Add(s.cfg.Amount, s.feeNeeded())
}

// feeNeeded is the PQC a token claim requires: fee headroom plus the reserve.
func (s *Server) feeNeeded() *big.Int {
	n := big.NewInt(1e15) // headroom for the transaction fee
	if s.cfg.Reserve != nil {
		n.Add(n, s.cfg.Reserve)
	}
	return n
}

// tokenBalance returns the faucet's token balance, cached for a few seconds.
func (s *Server) tokenBalance(ctx context.Context, fresh bool) (*big.Int, error) {
	s.balMu.Lock()
	defer s.balMu.Unlock()
	if !fresh && s.tokBal != nil && time.Since(s.tokBalAt) < 5*time.Second {
		return s.tokBal, nil
	}
	b, err := s.cfg.Token.BalanceOf(ctx, s.c, s.from)
	if err != nil {
		return nil, err
	}
	s.tokBal, s.tokBalAt = b, time.Now()
	return b, nil
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if _, _, err := s.balance(ctx, false); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "node unreachable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

var errBadAddr = errors.New("enter a 0x address (40 hex digits)")

func (s *Server) parseRecipient(a string) (common.Address, error) {
	a = strings.TrimSpace(a)
	if !strings.HasPrefix(a, "0x") && !strings.HasPrefix(a, "0X") {
		a = "0x" + a
	}
	if !common.IsHexAddress(a) {
		return common.Address{}, errBadAddr
	}
	addr := common.HexToAddress(a)
	// The zero address, precompiles and the chain's system contracts
	// (0x…fa01 validator set, 0x…fa02 fee pool, ...) all live in the low range.
	if new(big.Int).SetBytes(addr[:]).Cmp(big.NewInt(0x10000)) < 0 {
		return common.Address{}, errors.New("that is a system address")
	}
	if addr == s.from {
		return common.Address{}, errors.New("that is the faucet's own address")
	}
	return addr, nil
}

func (s *Server) challenge(w http.ResponseWriter, r *http.Request) {
	addr, err := s.parseRecipient(r.URL.Query().Get("address"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"challenge": s.pow.Issue(addr), "bits": s.pow.Bits})
}

type claimReq struct {
	Address   string `json:"address"`
	Challenge string `json:"challenge"`
	Nonce     string `json:"nonce"`
	Asset     string `json:"asset"` // "" or "coin" = PQC; "token" = the configured ERC-20
}

func (s *Server) claim(w http.ResponseWriter, r *http.Request) {
	var req claimReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request")
		return
	}
	addr, err := s.parseRecipient(req.Address)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	local := s.isLocal(r)
	if s.pow.Bits > 0 && !local {
		if err := s.pow.Check(req.Challenge, addr, req.Nonce); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	tok := s.cfg.Token
	lim := s.limiter
	switch strings.ToLower(req.Asset) {
	case "", "coin", "pqc":
		tok = nil
	case "token":
		if tok == nil {
			writeErr(w, http.StatusBadRequest, "this faucet hands out no token")
			return
		}
		lim = s.tokLim
	default:
		if tok == nil || !strings.EqualFold(req.Asset, tok.Symbol) {
			writeErr(w, http.StatusBadRequest, "unknown asset")
			return
		}
		lim = s.tokLim
	}
	symbol, amount, format := "PQC", s.cfg.Amount, client.FormatCoin
	if tok != nil {
		symbol, amount, format = tok.Symbol, tok.Amount, tok.Format
	}

	ip := s.clientIP(r)
	var res *Reservation // nil for local requests: they are not counted
	if !local {
		if res, err = lim.Reserve(strings.ToLower(addr.Hex()), IPKey(ip)); err != nil {
			var el *ErrLimited
			if errors.As(err, &el) {
				el.Asset = symbol
			}
			writeErr(w, http.StatusTooManyRequests, err.Error())
			return
		}
	}
	committed := false
	defer func() {
		if !committed && res != nil {
			res.Release()
		}
	}()

	// Not tied to the request: once queued the transfer may be sent even if
	// the client goes away, and the quota must then still be committed.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	unreachable := func(what string, err error) {
		log.Printf("claim %s %s: %s: %v", symbol, addr, what, err)
		writeErr(w, http.StatusBadGateway, "node unreachable; try again later")
	}
	maxRecv := s.cfg.MaxRecipientBal
	if tok != nil {
		maxRecv = tok.MaxRecipientBal
	}
	if maxRecv != nil && !local {
		var bal *big.Int
		if tok != nil {
			bal, err = tok.BalanceOf(ctx, s.c, addr)
		} else {
			bal, err = s.c.Balance(ctx, addr)
		}
		if err != nil {
			unreachable("recipient balance", err)
			return
		}
		if bal.Cmp(maxRecv) >= 0 {
			writeErr(w, http.StatusBadRequest, "this address already holds "+format(bal)+" "+symbol+"; the faucet is for empty accounts")
			return
		}
	}
	bal, _, err := s.balance(ctx, true)
	if err != nil {
		unreachable("faucet balance", err)
		return
	}
	need := s.needed()
	if tok != nil {
		need = s.feeNeeded()
	}
	if bal.Cmp(need) < 0 {
		writeErr(w, http.StatusServiceUnavailable, "the faucet is empty")
		return
	}
	if tok != nil {
		tb, err := s.tokenBalance(ctx, true)
		if err != nil {
			unreachable("faucet token balance", err)
			return
		}
		if tb.Cmp(tok.Amount) < 0 {
			writeErr(w, http.StatusServiceUnavailable, "the faucet is out of "+symbol)
			return
		}
	}

	var tx *types.Transaction
	if tok != nil {
		tx, err = s.sender.Call(ctx, tok.Address, TransferData(addr, tok.Amount))
	} else {
		tx, err = s.sender.Send(ctx, addr, s.cfg.Amount)
	}
	if err != nil {
		log.Printf("claim %s %s from %s: %v", symbol, addr, ip, err)
		if errors.Is(err, ErrBusy) {
			writeErr(w, http.StatusServiceUnavailable, err.Error())
		} else {
			writeErr(w, http.StatusBadGateway, "could not send the transfer; try again later")
		}
		return
	}
	committed = true
	if res != nil {
		if err := res.Commit(); err != nil {
			log.Printf("claim %s: saving limiter state: %v", addr, err)
		}
	}
	src := ip.String()
	if local {
		src += ", local: unlimited"
	}
	log.Printf("sent %s %s to %s (ip %s) tx %s nonce %d", format(amount), symbol, addr, src, tx.Hash(), tx.Nonce())
	out := map[string]any{"tx": tx.Hash().Hex(), "to": addr.Hex(), "amount": format(amount), "symbol": symbol}
	if s.cfg.Explorer != "" {
		out["link"] = strings.TrimRight(s.cfg.Explorer, "/") + "/tx/" + tx.Hash().Hex()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) txStatus(w http.ResponseWriter, r *http.Request) {
	hs := r.PathValue("hash")
	if len(hs) != 66 || !strings.HasPrefix(hs, "0x") {
		writeErr(w, http.StatusBadRequest, "bad hash")
		return
	}
	h := common.HexToHash(hs)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	rc, err := s.c.Receipt(ctx, h)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "node unreachable")
		return
	}
	if rc != nil {
		st := "failed"
		if rc["status"] == "0x1" {
			st = "success"
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": st, "blockNumber": rc["blockNumber"]})
		return
	}
	var tx map[string]any
	if err := s.c.Call(ctx, &tx, "eth_getTransactionByHash", h); err != nil {
		writeErr(w, http.StatusBadGateway, "node unreachable")
		return
	}
	if tx != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "pending"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "unknown"})
}

// clientIP is the TCP peer, or — when the peer is a trusted reverse proxy —
// the rightmost X-Forwarded-For entry that is not itself a trusted proxy.
// Proxies append the address they saw, so entries to the left of that one
// may be forged by the client and are never used. (X-Real-IP is not read:
// a proxy that does not overwrite it passes the client's own value through.)
func (s *Server) clientIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(host)
	if peer == nil || !s.trusted(peer) {
		return peer
	}
	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		parts := strings.Split(strings.Join(xff, ","), ",")
		for i := len(parts) - 1; i >= 0; i-- {
			ip := net.ParseIP(strings.TrimSpace(parts[i]))
			if ip == nil {
				break
			}
			if !s.trusted(ip) {
				return ip
			}
		}
	}
	return peer
}

// isLocal reports whether r comes straight from this machine: the TCP peer is
// a loopback address and the request carries no proxy header. A reverse proxy
// on the same host connects from loopback too, but adds X-Forwarded-For (or
// Forwarded / X-Real-IP / Via), so proxied traffic from the internet is never
// treated as local.
func (s *Server) isLocal(r *http.Request) bool {
	if !s.cfg.UnlimitedLocal {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	for _, h := range []string{"X-Forwarded-For", "Forwarded", "X-Real-IP", "Via", "X-Forwarded-Host"} {
		if len(r.Header.Values(h)) > 0 {
			return false
		}
	}
	return true
}

func (s *Server) trusted(ip net.IP) bool {
	for _, n := range s.cfg.TrustedProxies {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
