// Command pqfaucet is a web faucet for PQ-Chain devnet and testnet: it hands
// out a fixed amount of test coins per address, signed with SLH-DSA from a
// funded keystore account.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/wanchain/pure-pq-chain/client"
	"github.com/wanchain/pure-pq-chain/crypto/pq"
	"github.com/wanchain/pure-pq-faucet/faucet"
)

var networks = map[string]int64{"devnet": 7777, "testnet": 9999}

const mainnetChainID = 8888

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	rpcURL := flag.String("rpc", "http://127.0.0.1:8545", "node JSON-RPC URL (the faucet must be the only user of its key, and should talk to one node)")
	network := flag.String("network", "testnet", "devnet or testnet (the node's chain ID must match; mainnet is refused)")
	keyFile := flag.String("key", "", "faucet keystore file (required)")
	pwFile := flag.String("password-file", "", "keystore password file (else env PQ_PASSWORD)")
	listen := flag.String("listen", "127.0.0.1:8090", "HTTP listen address")
	amountS := flag.String("amount", "10", "PQC per claim")
	cooldown := flag.Duration("cooldown", 24*time.Hour, "time before the same address (or IP) may claim again")
	ipClaims := flag.Int("ip-claims", 3, "claims per client IP (IPv6 per /64) per cooldown; 0 = no IP limit")
	maxRecvS := flag.String("max-recipient-balance", "100", "refuse addresses already holding this many PQC; empty = no limit")
	reserveS := flag.String("reserve", "0", "stop paying out when the faucet balance would fall below this many PQC")
	powBits := flag.Int("pow-bits", 18, "proof-of-work difficulty in leading zero bits (0-32; 0 = off; each +1 doubles client work)")
	gasPriceS := flag.String("gasprice", "", "gas price in wei (default: node eth_gasPrice)")
	queue := flag.Int("queue", 64, "max transfers waiting to be signed; more are refused as busy")
	state := flag.String("state", "faucet-state.json", "file the claim history is kept in across restarts; empty = memory only")
	explorer := flag.String("explorer", "", "block explorer base URL for transaction links, e.g. https://explorer.example")
	proxies := flag.String("trusted-proxies", "127.0.0.1/32,::1/128", "comma-separated CIDRs of reverse proxies whose X-Forwarded-For is trusted; empty = none")
	flag.Parse()

	wantID, ok := networks[*network]
	if !ok {
		return fmt.Errorf("--network must be devnet or testnet (a mainnet faucet is not supported)")
	}
	if *keyFile == "" {
		return errors.New("--key is required")
	}
	if *powBits < 0 || *powBits > 32 {
		return errors.New("--pow-bits must be 0-32")
	}
	amount, err := client.ParseCoin(*amountS)
	if err != nil {
		return fmt.Errorf("--amount: %w", err)
	}
	var maxRecv *big.Int
	if strings.TrimSpace(*maxRecvS) != "" {
		if maxRecv, err = client.ParseCoin(*maxRecvS); err != nil {
			return fmt.Errorf("--max-recipient-balance: %w", err)
		}
	}
	reserve := new(big.Int)
	if *reserveS != "0" && *reserveS != "" {
		if reserve, err = client.ParseCoin(*reserveS); err != nil {
			return fmt.Errorf("--reserve: %w", err)
		}
	}
	var gasPrice *big.Int
	if *gasPriceS != "" {
		var ok bool
		if gasPrice, ok = new(big.Int).SetString(*gasPriceS, 10); !ok || gasPrice.Sign() < 0 {
			return errors.New("bad --gasprice")
		}
	}
	var trusted []*net.IPNet
	for _, c := range strings.Split(*proxies, ",") {
		if c = strings.TrimSpace(c); c == "" {
			continue
		}
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return fmt.Errorf("--trusted-proxies: %w", err)
		}
		trusted = append(trusted, n)
	}

	pw, err := password(*pwFile)
	if err != nil {
		return err
	}
	key, err := pq.LoadKeyFile(*keyFile, pw)
	if err != nil {
		return fmt.Errorf("load key: %w", err)
	}

	c, err := client.Dial(*rpcURL)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	chainID, err := c.ChainID(ctx)
	if err == nil && chainID.Int64() == mainnetChainID {
		err = errors.New("the node is on mainnet (chain ID 8888); refusing to run a faucet there")
	} else if err == nil && chainID.Int64() != wantID {
		err = fmt.Errorf("the node's chain ID is %s, but --network %s is %d", chainID, *network, wantID)
	}
	if err != nil {
		cancel()
		return err
	}
	bal, err := c.Balance(ctx, key.Address())
	period := blockPeriod(ctx, c)
	cancel()
	if err != nil {
		return err
	}

	limiter, err := faucet.NewLimiter(*cooldown, *ipClaims, *state)
	if err != nil {
		return fmt.Errorf("--state: %w", err)
	}
	sender := faucet.NewSender(c, key, chainID, gasPrice, period, *queue)
	srv := faucet.NewServer(faucet.Config{
		Network: *network, ChainID: chainID, Amount: amount, MaxRecipientBal: maxRecv, Reserve: reserve,
		Explorer: *explorer, TrustedProxies: trusted,
	}, c, key.Address(), sender, limiter, faucet.NewPoW(*powBits, 10*time.Minute))

	log.Printf("faucet %s (%s) on %s chain %s: balance %s PQC, %s PQC per claim, cooldown %s, pow %d bits",
		key.Address(), key.Alg(), *network, chainID, client.FormatCoin(bal), client.FormatCoin(amount), *cooldown, *powBits)

	hs := &http.Server{
		Addr: *listen, Handler: srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 20 * time.Second,
		WriteTimeout: 3 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10,
	}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	log.Printf("listening on http://%s", *listen)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errc:
		return err
	case s := <-sig:
		log.Printf("%s: shutting down", s)
	}
	sctx, scancel := context.WithTimeout(context.Background(), time.Minute)
	defer scancel()
	return hs.Shutdown(sctx)
}

// blockPeriod reads the block interval from pq_chainInfo; 5s if unavailable.
func blockPeriod(ctx context.Context, c *client.Client) time.Duration {
	var info map[string]any
	if err := c.Call(ctx, &info, "pq_chainInfo"); err == nil {
		for _, k := range []string{"period", "blockPeriod"} {
			if v, ok := info[k].(float64); ok && v > 0 {
				return time.Duration(v) * time.Second
			}
		}
	}
	return 5 * time.Second
}

func password(file string) (string, error) {
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	if pw, ok := os.LookupEnv("PQ_PASSWORD"); ok {
		return pw, nil
	}
	return "", errors.New("give the keystore password with --password-file or env PQ_PASSWORD")
}
