package faucet

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/wanchain/pure-pq-chain/client"
)

// Token is an ERC-20 contract the faucet also hands out (e.g. PUSDT). The
// faucet transfers from its own token balance; it never mints.
type Token struct {
	Address         common.Address
	Symbol          string
	Decimals        int
	Amount          *big.Int // per claim, in the token's smallest unit
	MaxRecipientBal *big.Int // refuse when the recipient already holds this much; nil = no limit
	Bal0            *big.Int // faucet's balance at startup (for the log line)
}

// ERC-20 function selectors.
var (
	selSymbol    = []byte{0x95, 0xd8, 0x9b, 0x41} // symbol()
	selDecimals  = []byte{0x31, 0x3c, 0xe5, 0x67} // decimals()
	selBalanceOf = []byte{0x70, 0xa0, 0x82, 0x31} // balanceOf(address)
	selTransfer  = []byte{0xa9, 0x05, 0x9c, 0xbb} // transfer(address,uint256)
)

// LoadToken reads the symbol and decimals of the ERC-20 contract at addr.
func LoadToken(ctx context.Context, c *client.Client, addr common.Address) (*Token, error) {
	out, err := c.CallContract(ctx, common.Address{}, addr, selDecimals)
	if err != nil {
		return nil, fmt.Errorf("decimals(): %w", err)
	}
	if len(out) != 32 {
		return nil, fmt.Errorf("%s is not an ERC-20 contract (decimals() returned %d bytes)", addr, len(out))
	}
	dec := new(big.Int).SetBytes(out)
	if !dec.IsUint64() || dec.Uint64() > 36 {
		return nil, fmt.Errorf("decimals() = %s is out of range", dec)
	}
	out, err = c.CallContract(ctx, common.Address{}, addr, selSymbol)
	if err != nil {
		return nil, fmt.Errorf("symbol(): %w", err)
	}
	sym, err := abiString(out)
	if err != nil {
		return nil, fmt.Errorf("symbol(): %w", err)
	}
	return &Token{Address: addr, Symbol: sym, Decimals: int(dec.Uint64())}, nil
}

// abiString decodes an ABI-encoded dynamic string return value.
func abiString(b []byte) (string, error) {
	if len(b) < 64 {
		return "", errors.New("short result")
	}
	off := new(big.Int).SetBytes(b[:32])
	if !off.IsUint64() || off.Uint64()+32 > uint64(len(b)) {
		return "", errors.New("bad string offset")
	}
	o := off.Uint64()
	n := new(big.Int).SetBytes(b[o : o+32])
	if !n.IsUint64() || n.Uint64() > 64 || o+32+n.Uint64() > uint64(len(b)) {
		return "", errors.New("bad string length")
	}
	s := string(b[o+32 : o+32+n.Uint64()])
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("symbol has control characters")
		}
	}
	return s, nil
}

// BalanceOf returns who's token balance in the smallest unit.
func (t *Token) BalanceOf(ctx context.Context, c *client.Client, who common.Address) (*big.Int, error) {
	data := append(append([]byte{}, selBalanceOf...), common.LeftPadBytes(who[:], 32)...)
	out, err := c.CallContract(ctx, common.Address{}, t.Address, data)
	if err != nil {
		return nil, err
	}
	if len(out) != 32 {
		return nil, fmt.Errorf("balanceOf returned %d bytes", len(out))
	}
	return new(big.Int).SetBytes(out), nil
}

// TransferData is the calldata of transfer(to, amount).
func TransferData(to common.Address, amount *big.Int) []byte {
	data := append([]byte{}, selTransfer...)
	data = append(data, common.LeftPadBytes(to[:], 32)...)
	return append(data, common.LeftPadBytes(amount.Bytes(), 32)...)
}

// Format renders v (smallest unit) in whole tokens, e.g. 1000000 -> "1".
func (t *Token) Format(v *big.Int) string { return FormatUnits(v, t.Decimals) }

// FormatUnits renders v / 10^dec without trailing zeros.
func FormatUnits(v *big.Int, dec int) string {
	neg := v.Sign() < 0
	a := new(big.Int).Abs(v)
	q, r := new(big.Int).QuoRem(a, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(dec)), nil), new(big.Int))
	s := q.String()
	if r.Sign() != 0 {
		s += "." + strings.TrimRight(fmt.Sprintf("%0*s", dec, r.String()), "0")
	}
	if neg {
		s = "-" + s
	}
	return s
}

// ParseUnits parses a non-negative decimal like "1000" or "0.5" into the
// smallest unit of a token with dec decimals.
func ParseUnits(s string, dec int) (*big.Int, error) {
	s = strings.TrimSpace(s)
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" && frac == "" || len(frac) > dec || strings.ContainsAny(whole+frac, "+- ") {
		return nil, fmt.Errorf("bad amount %q (at most %d decimals)", s, dec)
	}
	frac += strings.Repeat("0", dec-len(frac))
	v, ok := new(big.Int).SetString(whole+frac, 10)
	if !ok || v.Sign() < 0 {
		return nil, fmt.Errorf("bad amount %q", s)
	}
	return v, nil
}
