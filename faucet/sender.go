package faucet

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/wanchain/pure-pq-chain/client"
	"github.com/wanchain/pure-pq-chain/core"
	"github.com/wanchain/pure-pq-chain/core/types"
	"github.com/wanchain/pure-pq-chain/crypto/pq"
)

// Sender signs and submits transfers one at a time from a single goroutine.
// Each transfer takes its nonce from the node's pending nonce (the pool
// admits transactions synchronously and counts pooled ones), so as long as
// the faucet key is used only by this process and only this node is
// written to, consecutive transfers get consecutive nonces with no local
// bookkeeping to drift.
type Sender struct {
	c        *client.Client
	key      *pq.PrivateKey
	chainID  *big.Int
	gasPrice *big.Int // nil = node's eth_gasPrice
	period   time.Duration
	jobs     chan *job
}

type job struct {
	ctx  context.Context
	to   common.Address
	val  *big.Int
	data []byte // nil = plain coin transfer
	done chan result
}

type result struct {
	tx  *types.Transaction
	err error
}

var ErrBusy = errors.New("faucet is busy; try again in a minute")

func NewSender(c *client.Client, key *pq.PrivateKey, chainID, gasPrice *big.Int, blockPeriod time.Duration, queue int) *Sender {
	s := &Sender{c: c, key: key, chainID: chainID, gasPrice: gasPrice, period: blockPeriod, jobs: make(chan *job, queue)}
	go s.loop()
	return s
}

// Send queues a transfer and waits until it is accepted by the node's pool
// (not until it is mined). It fails fast with ErrBusy when the queue is full.
func (s *Sender) Send(ctx context.Context, to common.Address, val *big.Int) (*types.Transaction, error) {
	return s.enqueue(&job{ctx: ctx, to: to, val: val})
}

// Call queues a contract call (e.g. an ERC-20 transfer) carrying no value;
// its gas limit is estimated with 20% headroom.
func (s *Sender) Call(ctx context.Context, contract common.Address, data []byte) (*types.Transaction, error) {
	return s.enqueue(&job{ctx: ctx, to: contract, val: new(big.Int), data: data})
}

func (s *Sender) enqueue(j *job) (*types.Transaction, error) {
	ctx := j.ctx
	j.done = make(chan result, 1)
	select {
	case s.jobs <- j:
	default:
		return nil, ErrBusy
	}
	select {
	case r := <-j.done:
		return r.tx, r.err
	case <-ctx.Done():
		// The worker may still send it; the caller cannot know. Callers use a
		// context that outlives a normal send (see Server.claim).
		return nil, ctx.Err()
	}
}

func (s *Sender) loop() {
	for j := range s.jobs {
		if j.ctx.Err() != nil {
			j.done <- result{err: j.ctx.Err()}
			continue
		}
		tx, err := s.send(j)
		j.done <- result{tx, err}
	}
}

func (s *Sender) send(j *job) (*types.Transaction, error) {
	// The pool holds at most 64 pending txs per account: when full, wait for
	// blocks to drain it rather than fail the claim.
	deadline := time.Now().Add(3*s.period + 10*time.Second)
	for {
		tx, err := s.sendOnce(j)
		if err == nil {
			return tx, nil
		}
		msg := err.Error()
		retry := strings.Contains(msg, "too many pending txs") || strings.Contains(msg, "already known") ||
			strings.Contains(msg, core.ErrNonceTooLow.Error())
		if !retry || time.Now().After(deadline) || j.ctx.Err() != nil {
			return nil, err
		}
		log.Printf("send to %s: %v; retrying", j.to, err)
		select {
		case <-time.After(time.Second):
		case <-j.ctx.Done():
			return nil, j.ctx.Err()
		}
	}
}

func (s *Sender) sendOnce(j *job) (*types.Transaction, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	gp := s.gasPrice
	if gp == nil {
		var err error
		if gp, err = s.c.GasPrice(ctx); err != nil {
			return nil, fmt.Errorf("gas price: %w", err)
		}
	}
	nonce, err := s.c.PendingNonce(ctx, s.key.Address())
	if err != nil {
		return nil, fmt.Errorf("nonce: %w", err)
	}
	to := j.to
	gas := core.IntrinsicGas(nil)
	if j.data != nil {
		g, err := s.c.EstimateGas(ctx, s.key.Address(), &to, j.data, j.val)
		if err != nil {
			return nil, fmt.Errorf("estimate gas: %w", err)
		}
		gas = g + g/5
	}
	tx, err := types.SignTx(types.NewTx(types.TxData{
		ChainID: s.chainID, Nonce: nonce, GasPrice: gp, Gas: gas, To: &to, Value: j.val, Data: j.data,
	}), s.key)
	if err != nil {
		return nil, fmt.Errorf("sign: %w", err)
	}
	if _, err := s.c.SendTransaction(ctx, tx); err != nil {
		return nil, err
	}
	return tx, nil
}
