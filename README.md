# PQ-Chain 水龙头

PQ-Chain（纯抗量子链，代码在 [pure-pq-chain](../pure-pq-chain)）devnet / testnet 的测试币水龙头：单个 Go 二进制 `pqfaucet`，内嵌网页，用 SLH-DSA 签名的账户发币。

- 只支持 devnet（7777）和 testnet（9999）：启动时核对节点的 chainId，**节点在 mainnet（8888）时拒绝启动**
- 每个地址每个冷却期（默认 24 小时）领一次；每个客户端 IP（IPv6 按 /64）每个冷却期最多 `--ip-claims` 次（默认 3）；领取记录写入 `--state` 文件，重启不清零
- 防机器人：浏览器里做 hashcash 工作量证明（SHA-256 前导零位，默认 18 位，普通电脑 1 秒以内），挑战由服务端 HMAC 签发、绑定领取地址、10 分钟过期、只能用一次，服务端不保存未用的挑战；不依赖第三方验证码
- 已持有 ≥ `--max-recipient-balance`（默认 100 PQC）的地址不发；余额低于 `数额 + --reserve` 时停发，网页显示"水龙头已空"
- 拒绝零地址、预编译和系统合约（`0x…fa01` 等，低于 `0x10000` 的地址）以及水龙头自己的地址
- 转账由一个 goroutine 串行签名提交，nonce 每次取节点的 pending nonce（交易池同步接收并计入池内交易），并发领取不会撞 nonce；某账户在池里已有 64 笔待打包时，等出块后重试而不是失败
- 先预留额度、发送成功才写入记录，发送失败自动退回额度
- **本机访问不限制**：在水龙头所在机器上访问（`127.0.0.1` / `::1`）可以无限次领取，不做工作量证明、不计冷却期、不查接收地址余额；外部访问照常限制。见下文[本机访问不限制](#本机访问不限制)
- 可选同时发放 ERC-20 测试代币（PUSDT，PQ USDT，6 位小数），默认每次 **1000 个**：网页上选"10 PQC"或"1000 PUSDT"；代币从水龙头账户自己的代币余额里 `transfer`（不增发），gas 用 PQC 支付；代币和 PQC 的冷却期分开计算（同一地址 24 小时内两种各领一次），见下文[发放 PUSDT 代币](#发放-pusdt-代币)

## 构建

依赖 Go 1.25.5，以及同级目录下的 `pure-pq-chain` 源码（`go.mod` 用 `replace` 指向 `../pure-pq-chain`）。

```bash
go build -o bin/ ./cmd/pqfaucet
go test ./...
```

## 一键启动：`scripts/faucet.sh`

```bash
./scripts/faucet.sh start      # 需要时自动编译，后台启动，等到能访问后打印地址
./scripts/faucet.sh status     # 进程、水龙头地址、余额、当前高度
./scripts/faucet.sh logs       # 跟踪日志（每次发放一行）
./scripts/faucet.sh stop       # 停止；restart 重启；run 前台运行（给 systemd / docker 用）
./scripts/update.sh            # 更新：git pull + 重新编译 + 正在运行时用原参数重启（同 faucet.sh update）
```

**启动时先确认网络目录**：在终端里运行 `start` / `run` 时，脚本先显示默认网络目录 `../pure-pq-chain/devnet7`（`pqwallet init` / `devnet.sh` 生成的目录）以及里面找到了什么，直接回车使用默认目录，或输入另一个目录（不存在会再问一次）。不需要设置任何环境变量：

```
$ ./scripts/faucet.sh start
Network directory (genesis.json, keystore/, password.txt):
  default: /home/jacob/wanchain/pure-pq-chain/devnet7
           genesis.json found, keystore 3 file(s), password.txt found
Press Enter to use the default, or type another directory: ~/pq-testnet
  using:   /home/jacob/pq-testnet (genesis.json found, keystore 1 file(s), password.txt missing)
password file not found: /home/jacob/pq-testnet/password.txt
Enter the keystore password for UTC--....json:
network:  testnet (/home/jacob/pq-testnet/genesis.json)
...
started (pid 12345): http://127.0.0.1:9545
```

从选定的目录中读取：

| 读什么 | 默认 | 也可以用环境变量指定（指定后不再询问） |
| --- | --- | --- |
| 网络 | `genesis.json` 里的 chainId：7777 → devnet，9999 → testnet，8888（mainnet）拒绝 | `GENESIS=...` |
| 水龙头账户 | `keystore/` 下按文件名排序的**第一个**文件（即最早生成的账户） | `KEY=...` |
| 密码 | `password.txt` | `PASSWORD_FILE=...` 或 `PQ_PASSWORD=...` |
| 目录 | `../pure-pq-chain/devnet7` | `NET_DIR=...` |
| PUSDT 代币 | `../pure-pq-dapp/pq-usdt/deploy-result.json` 里的合约地址（该文件的 chainId 与 genesis 一致、且节点上确有这个合约时才用；否则只发 PQC） | `TOKEN=0x...`；`TOKEN=none` 关闭；每次数额 `TOKEN_AMOUNT=1000` |

**缺文件时提示输入**：选定的目录里找不到 genesis 或 keystore 时提示输入文件路径（路径不存在会再问一次），找不到密码文件时提示输入密码（不回显，只传给本次启动的进程，不写入磁盘）。

**不在终端里运行**（systemd、cron、管道）时不询问任何问题：直接使用默认目录（或 `NET_DIR`），缺文件时报错并说明该设置哪个变量。

其他设置：`RPC`（默认 `http://127.0.0.1:8545`）、`LISTEN`（默认 `127.0.0.1:9545`）、`EXPLORER`、`DATA`（领取记录、日志、pid 文件，默认 `./faucet-data`）、`EXTRA_ARGS`（其他 pqfaucet 参数，如 `"--amount 5 --pow-bits 16"`）。

### 更新：`scripts/update.sh`

`start` 只会在源码比二进制新时重新编译，**不会拉取代码**，水龙头已在运行时也不会重启。要更新到 GitHub 上的最新版本，运行：

```bash
./scripts/update.sh
```

它依次做：

1. `git pull --ff-only`，并列出这次拉下来的提交；本地有和更新冲突的修改或提交时停止，提示先处理（`git status`），什么都不改
2. 重新编译（Go 有编译缓存，没有变化时很快；`../pure-pq-chain` 改动也会被编进去）。先编译到临时文件，**编译失败时旧的二进制和正在运行的水龙头都不动**
3. 水龙头正在运行、且运行的不是这个新二进制时，用**和上次启动完全相同的参数**重启（从进程命令行读取：网络目录、keystore、端口、代币等都不变，不会再问目录），等到能访问后打印地址；二进制没有变化时不重启
4. 没在运行时只更新代码和二进制，提示用 `start` 启动

```
$ ./scripts/update.sh
pulling main from https://github.com/13552128609/pure-pq-faucet.git ...
updated 3dd55d5..6a1b2c3:
  6a1b2c3 ...
building .../bin/pqfaucet ...
binary updated
restarting (pid 712357) with the same arguments ...
stopped
started (pid 720001): http://127.0.0.1:9545   log: .../faucet-data/pqfaucet.log
```

- 上次启动时密码是手动输入或用 `PQ_PASSWORD` 给的（没有 `--password-file`）：在终端里会再提示输入一次密码；非终端运行时需要设置 `PQ_PASSWORD`
- 只拉取水龙头仓库，不更新 `../pure-pq-chain`；链代码要更新时先在那个目录 `git pull`，再运行 `update.sh`
- 重启有几秒钟不可访问；领取记录在 `faucet-data/` 里，不受影响
- 用 systemd 管理（没有用 `faucet.sh start` 启动）时，`update.sh` 只更新代码和 `bin/pqfaucet`，然后自己 `systemctl restart pqfaucet`（`ExecStart` 指向别处的二进制时先复制过去）

下面是不用脚本、手动启动的方式。

## 发放 PUSDT 代币

PUSDT 合约在 [pure-pq-dapp/pq-usdt](../pure-pq-dapp/pq-usdt)，部署者（owner）拿到初始发行的 10 亿枚。水龙头用 `transfer` 从自己的余额里发，所以：

1. 水龙头账户必须持有 PUSDT。devnet7 上 PUSDT 由 keystore 第一个账户部署，正好就是水龙头账户，无需额外操作；testnet 上请用部署者账户给水龙头地址转一笔 PUSDT，或者在部署时让 `initialMint` 直接发到水龙头地址
2. 启动时加 `--token <合约地址>`（一键脚本会自动从 `deploy-result.json` 读取）：

```bash
./bin/pqfaucet --network devnet ... \
    --token 0xebab4Cc0f9473d78fD552F243E762d23de0C197b \
    --token-amount 1000 --token-max-recipient-balance 10000
```

启动时从合约读取 `symbol()` 和 `decimals()`，日志打印 `token PUSDT 0x…: 1000 per claim (faucet holds …)`；地址不是 ERC-20 合约时报错退出。

- 每次发放 `--token-amount` 个（默认 1000），已持有 ≥ `--token-max-recipient-balance`（默认 10000）的地址不发
- 代币领取记录单独保存在 `--state` 旁边的 `*.token.json`（如 `faucet-data/state.token.json`），冷却期和 IP 限制与 PQC 相同但分开计数
- 代币余额不足或水龙头 PQC 不够付 gas 时，网页上代币选项显示"已发完"；PQC 选项不受影响
- 一次代币转账约 55,000 gas（devnet 1 gwei 下约 0.000055 PQC）

## 本机访问不限制

在水龙头所在的机器上访问时（浏览器打开 `http://127.0.0.1:9545`，或本机脚本调用接口），**不做任何限制，可以无限次领取** PQC 和 PUSDT，方便本机开发、测试脚本批量给账户打币。默认开启。

本机请求跳过：

| 限制 | 外部访问 | 本机访问 |
| --- | --- | --- |
| 工作量证明（PoW） | 要做 | 不做（`/api/info` 返回 `powBits: 0`，网页直接提交） |
| 同一地址冷却期（默认 24 小时） | 每种资产一次 | 不限，也不写入领取记录 |
| 同一 IP 次数（默认 3 次） | 限制 | 不限 |
| 接收地址已有余额（100 PQC / 10000 PUSDT） | 超过就拒绝 | 不检查 |
| 水龙头余额 | 不够就停发 | **同样停发**（唯一仍然有效的限制） |

网页上的 "Limit" 一栏显示 `None (local access)`，`/api/info` 返回 `"unlimited": true`，日志里这类发放标注 `local: unlimited`。

本机脚本直接调用，不需要 challenge 和 nonce：

```bash
# 领 10 PQC
curl -s http://127.0.0.1:9545/api/claim -H 'Content-Type: application/json' \
    -d '{"address":"0x收款地址"}'
# 领 1000 PUSDT
curl -s http://127.0.0.1:9545/api/claim -H 'Content-Type: application/json' \
    -d '{"address":"0x收款地址","asset":"token"}'
# 给同一地址连领 5 次
for i in 1 2 3 4 5; do
  curl -s http://127.0.0.1:9545/api/claim -H 'Content-Type: application/json' -d '{"address":"0x收款地址"}'; echo
done
```

**怎样才算"本机"**：TCP 连接来自 loopback 地址（`127.0.0.1`、`::1`），并且请求里没有任何代理头（`X-Forwarded-For`、`Forwarded`、`X-Real-IP`、`Via`、`X-Forwarded-Host`）。

| 访问方式 | 算本机吗 |
| --- | --- |
| 本机浏览器 / curl 访问 `127.0.0.1:9545` 或 `localhost:9545` | 算 |
| 用 `ssh -L 9545:127.0.0.1:9545` 隧道从别的电脑访问 | 算（连接由本机 sshd 发起；能登录这台机器的人本来就能用水龙头密钥） |
| 同一局域网用本机 IP（如 `192.168.x.x:9545`，需 `--listen 0.0.0.0:9545`） | 不算 |
| 经同机 nginx 转发的外部访问 | 不算：nginx 按下文配置会加 `X-Forwarded-For` |
| 水龙头跑在 Docker 里、通过端口映射访问 | 不算：容器看到的对端是网桥地址，不是 loopback |

**对外服务时注意**：反向代理**必须**加 `X-Forwarded-For`（下文 nginx 配置里的 `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`）。如果漏掉这一行，所有外部请求在水龙头看来都是"来自本机、无代理头"，就全部不受限制。不放心或者用的代理不能保证加这个头时，用 `--unlimited-local=false` 关掉本功能（一键脚本：`EXTRA_ARGS="--unlimited-local=false"`），关掉后本机访问和外部访问一样受限。

## 启动：devnet（本机开发）

devnet 的 genesis 已给几个账户预分配了余额，直接拿其中一个当水龙头账户即可。

```bash
# 1. 启动本机 devnet（在 pure-pq-chain 目录；首次运行自动生成密钥、genesis 和有余额的账户）
cd ../pure-pq-chain
./scripts/devnet.sh start
./scripts/devnet.sh status                  # 高度在涨即正常
grep '^account' devnet7/create.log          # 有余额的账户及其 keystore 文件

# 2. 启动水龙头（回到 pure-pq-faucet 目录）
cd ../pure-pq-faucet
go build -o bin/ ./cmd/pqfaucet
./bin/pqfaucet --network devnet \
    --rpc http://127.0.0.1:8545 \
    --key "$(ls ../pure-pq-chain/devnet7/keystore/*.json | head -n 1)" \
    --password-file ../pure-pq-chain/devnet7/password.txt \
    --state devnet-state.json
```

浏览器打开 `http://127.0.0.1:9545`。

- `--key` 换成 `create.log` 里任意一个 `account` 的 keystore；**不要用 `validator*` 目录下的验证者密钥**
- 本机访问本来就不限次数（见[本机访问不限制](#本机访问不限制)）；要在本机测试限频本身时，加 `--unlimited-local=false --cooldown 1m`
- 重建 devnet（`devnet.sh reset`）后账户地址会变，`--key` 要跟着换，旧的 `--state` 文件可以删掉
- devnet 端口改过（`HTTP_BASE`）时，`--rpc` 跟着改

## 启动：testnet（对外服务）

部署结构：水龙头 → 本机的一个**非验证者全节点**（HTTP RPC 只监听 127.0.0.1）→ testnet；对外只暴露 nginx。不要连验证者的 RPC，也不要用验证者密钥。

**1. 准备水龙头账户并充值**

```bash
cd ../pure-pq-chain && go build -o bin/ ./cmd/...
./bin/pqwallet new --dir ~/pq-faucet/key              # SLH-DSA-SHAKE-128s，记下地址
printf '%s' '密码' > ~/pq-faucet/password.txt && chmod 600 ~/pq-faucet/password.txt
```

给这个地址打币：生成 genesis 时由协调人加 `--alloc 0x水龙头地址=数量`；或者 testnet 已经在跑时，从有余额的账户转入：

```bash
./bin/pqwallet transfer --rpc http://<任一节点>:8545 --key 有余额的keystore.json --to 0x水龙头地址 --value 100000 --wait
```

**2. 在同一台机器上跑一个 testnet 全节点**

```bash
cp networks/testnet/node.env.example ~/pq-faucet/node.env
# 编辑 node.env：GENESIS 指向公布的 testnet genesis；VALIDATOR_KEY / NODEKEY / PSK_FILE 留空（全节点）；
# PEERS 填哨兵或公网节点 host:port；HTTP=127.0.0.1:8545；MODE=pruned 即可（水龙头不需要历史）
./scripts/node.sh -c ~/pq-faucet/node.env start
./scripts/node.sh -c ~/pq-faucet/node.env status       # 等同步到最新高度
```

**3. 启动水龙头**

```bash
cd ../pure-pq-faucet && go build -o bin/ ./cmd/pqfaucet
./bin/pqfaucet --network testnet \
    --rpc http://127.0.0.1:8545 \
    --key ~/pq-faucet/key/UTC--*.json \
    --password-file ~/pq-faucet/password.txt \
    --state ~/pq-faucet/state.json \
    --listen 127.0.0.1:9545 \
    --amount 10 --cooldown 24h --ip-claims 3 --pow-bits 18 \
    --explorer https://<浏览器域名>
```

启动日志打印水龙头地址、余额和每次数额；节点的 chainId 不是 9999 时直接报错退出。`curl http://127.0.0.1:9545/healthz` 返回 `{"status":"ok"}` 即正常。

**4. 用 systemd 常驻**（`/etc/systemd/system/pqfaucet.service`）

```ini
[Unit]
Description=PQ-Chain testnet faucet
After=network-online.target

[Service]
User=pqfaucet
ExecStart=/opt/pqfaucet/bin/pqfaucet --network testnet --rpc http://127.0.0.1:8545 \
    --key /home/pqfaucet/pq-faucet/key/UTC--2026-12-09T00-00-00--xxxx.json \
    --password-file /home/pqfaucet/pq-faucet/password.txt \
    --state /home/pqfaucet/pq-faucet/state.json \
    --listen 127.0.0.1:9545 --explorer https://<浏览器域名>
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

systemd 不展开通配符，`--key` 要写完整文件名。然后 `systemctl enable --now pqfaucet`，`journalctl -u pqfaucet -f` 看发放记录。最后按下文配置 nginx 对外提供 HTTPS。

余额不足时网页显示"水龙头已空"并停止发放，从别的账户往水龙头地址转币即可恢复，无需重启。

### 参数

| 参数 | 默认 | 说明 |
| --- | --- | --- |
| `--rpc` | `http://127.0.0.1:8545` | 节点 JSON-RPC；只连一个节点 |
| `--network` | `testnet` | `devnet` 或 `testnet`，须与节点 chainId 一致 |
| `--key` / `--password-file` | | 水龙头 keystore；密码也可用环境变量 `PQ_PASSWORD` |
| `--listen` | `127.0.0.1:9545` | HTTP 监听地址 |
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
| `--unlimited-local` | `true` | 本机（loopback、无 `X-Forwarded-For` / `Forwarded` / `X-Real-IP` / `Via` 头）请求不做 PoW、不限次数、不查接收地址余额 |
| `--token` | | 同时发放的 ERC-20 合约地址（如 PUSDT）；空 = 只发 PQC |
| `--token-amount` | `1000` | 每次发放的代币数（按合约的 decimals 换算） |
| `--token-max-recipient-balance` | `10000` | 接收地址代币余额达到此值时拒绝；空 = 不限 |

**注意**：水龙头账户只能由这一个进程使用（否则 nonce 会冲突），也不要用验证者密钥。

## 部署在反向代理后

客户端 IP 取自 TCP 对端；对端在 `--trusted-proxies` 内时，取 `X-Forwarded-For` 中从右往左第一个不属于可信代理的地址（代理追加的那一项，客户端伪造的左侧条目不会被采用）。不读取 `X-Real-IP`。nginx：

```nginx
location / {
    proxy_pass http://127.0.0.1:9545;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_read_timeout 180s;   # 领取请求要等签名和提交，SLH-DSA-128s 约 1–2 秒，排队时更久
}
```

`X-Forwarded-For` 这一行不能省：nginx 从 127.0.0.1 连水龙头，少了这个头，外部请求会被当成本机访问而不受任何限制（见[本机访问不限制](#本机访问不限制)）。

## HTTP 接口

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/info` | 网络、chainId、水龙头地址、余额、每次数额、冷却期、PoW 难度；配置了代币时多一个 `token: {address, symbol, decimals, amount, balance, empty, maxRecipientBalance}` |
| GET | `/api/challenge?address=0x…` | 取工作量证明挑战 `{challenge, bits}` |
| POST | `/api/claim` | `{"address","challenge","nonce","asset"}`，`asset` 为空或 `"coin"` 领 PQC，`"token"`（或代币符号如 `"PUSDT"`）领代币；成功返回 `{tx, to, amount, symbol, link?}`；被限频返回 429 |
| GET | `/api/tx/<hash>` | `pending` / `success` / `failed` / `unknown` |
| GET | `/healthz` | 节点可达时 200 |

工作量证明：找到十进制字符串 `nonce`，使 `SHA-256(challenge + ":" + nonce)` 的前 `bits` 位为 0。`--pow-bits 0` 时 `challenge`、`nonce` 可省略。
