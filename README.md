# PQ-Chain 水龙头

PQ-Chain（纯抗量子链，代码在 [pure-pq-chain](../pure-pq-chain)）devnet / testnet 的测试币水龙头：单个 Go 二进制 `pqfaucet`，内嵌网页，用 SLH-DSA 签名的账户发币。

- 只支持 devnet（7777）和 testnet（9999）：启动时核对节点的 chainId，**节点在 mainnet（8888）时拒绝启动**
- 每个地址每个冷却期（默认 24 小时）领一次；每个客户端 IP（IPv6 按 /64）每个冷却期最多 `--ip-claims` 次（默认 3）；领取记录写入 `--state` 文件，重启不清零
- 防机器人：浏览器里做 hashcash 工作量证明（SHA-256 前导零位，默认 18 位，普通电脑 1 秒以内），挑战由服务端 HMAC 签发、绑定领取地址、10 分钟过期、只能用一次，服务端不保存未用的挑战；不依赖第三方验证码
- 已持有 ≥ `--max-recipient-balance`（默认 100 PQC）的地址不发；余额低于 `数额 + --reserve` 时停发，网页显示"水龙头已空"
- 拒绝零地址、预编译和系统合约（`0x…fa01` 等，低于 `0x10000` 的地址）以及水龙头自己的地址
- 转账由一个 goroutine 串行签名提交，nonce 每次取节点的 pending nonce（交易池同步接收并计入池内交易），并发领取不会撞 nonce；某账户在池里已有 64 笔待打包时，等出块后重试而不是失败
- 先预留额度、发送成功才写入记录，发送失败自动退回额度

## 构建

依赖 Go 1.25.5，以及同级目录下的 `pure-pq-chain` 源码（`go.mod` 用 `replace` 指向 `../pure-pq-chain`）。

```bash
go build -o bin/ ./cmd/pqfaucet
go test ./...
```

## 运行

```bash
# 1. 准备一个有余额的账户（testnet 可在 genesis 时用 --alloc 预分配，或从别的账户转入）
pqwallet new --dir faucet-key            # 默认 SLH-DSA-SHAKE-128s

# 2. 启动
PQ_PASSWORD=... ./bin/pqfaucet --network testnet --rpc http://127.0.0.1:8545 \
    --key faucet-key/UTC--*.json --amount 10 --explorer https://explorer.example
```

浏览器打开 `http://127.0.0.1:8090`。

本机 devnet 试用：

```bash
(cd ../pure-pq-chain && ./scripts/devnet.sh start)
./bin/pqfaucet --network devnet --key ../pure-pq-chain/devnet7/keystore/UTC--*8d44bc7c*.json \
    --password-file ../pure-pq-chain/devnet7/password.txt
```

### 参数

| 参数 | 默认 | 说明 |
| --- | --- | --- |
| `--rpc` | `http://127.0.0.1:8545` | 节点 JSON-RPC；只连一个节点 |
| `--network` | `testnet` | `devnet` 或 `testnet`，须与节点 chainId 一致 |
| `--key` / `--password-file` | | 水龙头 keystore；密码也可用环境变量 `PQ_PASSWORD` |
| `--listen` | `127.0.0.1:8090` | HTTP 监听地址 |
| `--amount` | `10` | 每次发放的 PQC |
| `--cooldown` | `24h` | 同一地址 / IP 再次领取的间隔 |
| `--ip-claims` | `3` | 每个 IP 每个冷却期最多领取次数，0 = 不限 |
| `--max-recipient-balance` | `100` | 接收地址余额达到此值时拒绝；空 = 不限 |
| `--reserve` | `0` | 水龙头保留的最低余额 |
| `--pow-bits` | `18` | 工作量证明难度（0–32，0 = 关闭；每 +1 客户端工作量翻倍） |
| `--gasprice` | 节点 `eth_gasPrice` | 固定 gas price（wei） |
| `--queue` | `64` | 等待签名的转账上限，超出返回"忙" |
| `--state` | `faucet-state.json` | 领取记录文件；空 = 只在内存 |
| `--explorer` | | 区块浏览器地址，网页和接口返回 `/tx/<hash>` 链接 |
| `--trusted-proxies` | `127.0.0.1/32,::1/128` | 信任其 `X-Forwarded-For` 的反向代理网段 |

**注意**：水龙头账户只能由这一个进程使用（否则 nonce 会冲突），也不要用验证者密钥。

## 部署在反向代理后

客户端 IP 取自 TCP 对端；对端在 `--trusted-proxies` 内时，取 `X-Forwarded-For` 中从右往左第一个不属于可信代理的地址（代理追加的那一项，客户端伪造的左侧条目不会被采用）。不读取 `X-Real-IP`。nginx：

```nginx
location / {
    proxy_pass http://127.0.0.1:8090;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_read_timeout 180s;   # 领取请求要等签名和提交，SLH-DSA-128s 约 1–2 秒，排队时更久
}
```

## HTTP 接口

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/info` | 网络、chainId、水龙头地址、余额、每次数额、冷却期、PoW 难度 |
| GET | `/api/challenge?address=0x…` | 取工作量证明挑战 `{challenge, bits}` |
| POST | `/api/claim` | `{"address","challenge","nonce"}`，成功返回 `{tx, to, amount, link?}`；被限频返回 429 |
| GET | `/api/tx/<hash>` | `pending` / `success` / `failed` / `unknown` |
| GET | `/healthz` | 节点可达时 200 |

工作量证明：找到十进制字符串 `nonce`，使 `SHA-256(challenge + ":" + nonce)` 的前 `bits` 位为 0。`--pow-bits 0` 时 `challenge`、`nonce` 可省略。
