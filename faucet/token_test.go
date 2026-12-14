package faucet

import (
	"encoding/hex"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

func TestUnits(t *testing.T) {
	for _, c := range []struct {
		in   string
		dec  int
		want string
	}{
		{"1000", 6, "1000000000"},
		{"0.5", 6, "500000"},
		{".25", 2, "25"},
		{"1.000001", 6, "1000001"},
		{"7", 0, "7"},
	} {
		v, err := ParseUnits(c.in, c.dec)
		if err != nil || v.String() != c.want {
			t.Errorf("ParseUnits(%q, %d) = %v, %v; want %s", c.in, c.dec, v, err, c.want)
		}
	}
	for _, bad := range []string{"", ".", "1.0000001", "-1", "+1", "1e3", "abc", "1 0"} {
		if v, err := ParseUnits(bad, 6); err == nil {
			t.Errorf("ParseUnits(%q) = %v; want error", bad, v)
		}
	}
	for _, c := range []struct {
		v    int64
		dec  int
		want string
	}{{1000000000, 6, "1000"}, {1500000, 6, "1.5"}, {1, 6, "0.000001"}, {0, 6, "0"}, {42, 0, "42"}} {
		if got := FormatUnits(big.NewInt(c.v), c.dec); got != c.want {
			t.Errorf("FormatUnits(%d, %d) = %s; want %s", c.v, c.dec, got, c.want)
		}
	}
}

func TestTransferData(t *testing.T) {
	to := common.HexToAddress("0x44Aa536540d774aD329c55BCA89693f7CA6D29cF")
	got := hex.EncodeToString(TransferData(to, big.NewInt(1000000000)))
	want := "a9059cbb" +
		"00000000000000000000000044aa536540d774ad329c55bca89693f7ca6d29cf" +
		"000000000000000000000000000000000000000000000000000000003b9aca00"
	if got != want {
		t.Fatalf("TransferData = %s\nwant %s", got, want)
	}
}

func TestABIString(t *testing.T) {
	b, _ := hex.DecodeString("0000000000000000000000000000000000000000000000000000000000000020" +
		"0000000000000000000000000000000000000000000000000000000000000005" +
		"5055534454000000000000000000000000000000000000000000000000000000")
	if s, err := abiString(b); err != nil || s != "PUSDT" {
		t.Fatalf("abiString = %q, %v", s, err)
	}
	if _, err := abiString(b[:40]); err == nil {
		t.Fatal("short input accepted")
	}
	bad := append([]byte{}, b...)
	bad[63] = 0xff // length past the end
	if _, err := abiString(bad); err == nil {
		t.Fatal("bad length accepted")
	}
}
