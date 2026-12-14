#!/usr/bin/env bash
# One-command faucet: finds the network directory made by pqwallet init / devnet.sh
# (genesis.json + keystore/ + password.txt), and runs pqfaucet with its first keystore account.
#
#   ./scripts/faucet.sh start         build if needed, start in the background
#   ./scripts/faucet.sh run           run in the foreground (for systemd / docker)
#   ./scripts/faucet.sh stop
#   ./scripts/faucet.sh status        pid, faucet address, balance, URL
#   ./scripts/faucet.sh logs          follow the log
#   ./scripts/faucet.sh update        git pull, rebuild, restart if running (same arguments as before)
#
# Settings (environment variables; every one is optional):
#   NET_DIR=../pure-pq-chain/devnet7      directory holding genesis.json, keystore/ and password.txt;
#                                         in a terminal, start/run show it and ask whether to use another
#   GENESIS=$NET_DIR/genesis.json         its chainId picks --network (7777 devnet, 9999 testnet; 8888 refused)
#   KEY=<first file in $NET_DIR/keystore> faucet keystore
#   PASSWORD_FILE=$NET_DIR/password.txt   keystore password
#   RPC=http://127.0.0.1:8545  LISTEN=127.0.0.1:9545  EXPLORER=
#   TOKEN=<PUSDT address>                 ERC-20 also handed out; default: the address in
#                                         ../pure-pq-dapp/pq-usdt/deploy-result.json when it is on this chain;
#                                         TOKEN=none turns it off
#   TOKEN_AMOUNT=1000                     tokens per claim
#   DATA=./faucet-data                    state file, log and pid file
#   EXTRA_ARGS="--amount 5 --pow-bits 16" any other pqfaucet flags
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
NET_DIR_SET=${NET_DIR:+1}
NET_DIR=$(realpath -m "${NET_DIR:-$ROOT/../pure-pq-chain/devnet7}")
GENESIS_SET=${GENESIS:-}
PASSWORD_FILE_SET=${PASSWORD_FILE:-}
[ -z "${KEY:-}" ] || KEY=$(realpath -m "$KEY")
RPC=${RPC:-http://127.0.0.1:8545}
LISTEN=${LISTEN:-127.0.0.1:9545}
EXPLORER=${EXPLORER:-}
TOKEN=${TOKEN:-}
TOKEN_AMOUNT=${TOKEN_AMOUNT:-1000}
TOKEN_DEPLOY=$(realpath -m "$ROOT/../pure-pq-dapp/pq-usdt/deploy-result.json")
DATA=$(realpath -m "${DATA:-$ROOT/faucet-data}")
EXTRA_ARGS=${EXTRA_ARGS:-}
BIN=$ROOT/bin/pqfaucet
PID=$DATA/pqfaucet.pid
LOG=$DATA/pqfaucet.log

die() { echo "error: $*" >&2; exit 1; }
running() { [ -f "$PID" ] && kill -0 "$(cat "$PID")" 2>/dev/null; }
tty_ok() { [ -t 0 ]; }

# ask_file VAR "what" "hint": prompt for a file path until it exists (terminal only).
ask_file() {
  local var=$1 what=$2 hint=$3 v
  tty_ok || die "$what not found: ${!var:-<none>} ($hint)"
  echo "$what not found: ${!var:-<none>}" >&2
  while :; do
    read -r -e -p "Enter the path of the $what: " v </dev/tty || die "no input"
    v=${v/#\~/$HOME}
    [ -f "$v" ] && break
    echo "  no such file: $v" >&2
  done
  printf -v "$var" '%s' "$(realpath "$v")"
}

describe_dir() { # one line: what the faucet would use from directory $1
  local d=$1 n=0 g=missing p=missing
  [ -f "$d/genesis.json" ] && g=found
  [ -f "$d/password.txt" ] && p=found
  [ -d "$d/keystore" ] && n=$(find "$d/keystore" -maxdepth 1 -type f -name '*.json' | wc -l)
  echo "genesis.json $g, keystore $n file(s), password.txt $p"
}

# choose_net_dir: in a terminal, show the default network directory and let the
# user press Enter to keep it or type another one. Skipped when NET_DIR was set,
# or when not on a terminal (the default is used).
choose_net_dir() {
  [ -z "$NET_DIR_SET" ] && tty_ok || return 0
  local v
  echo "Network directory (genesis.json, keystore/, password.txt):" >&2
  echo "  default: $NET_DIR" >&2
  echo "           $(describe_dir "$NET_DIR")" >&2
  while :; do
    read -r -e -p "Press Enter to use the default, or type another directory: " v </dev/tty || die "no input"
    [ -n "$v" ] || break
    v=${v/#\~/$HOME}
    if [ -d "$v" ]; then
      NET_DIR=$(realpath "$v")
      echo "  using:   $NET_DIR ($(describe_dir "$NET_DIR"))" >&2
      break
    fi
    echo "  no such directory: $v" >&2
  done
}

first_key() { # first keystore file by name (= oldest, the names start with the creation time)
  [ -d "$NET_DIR/keystore" ] || return 0
  find "$NET_DIR/keystore" -maxdepth 1 -type f -name '*.json' | sort | head -n 1
}

network() { # chainId in genesis.json -> devnet / testnet
  local id
  id=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["chainId"])' "$GENESIS") ||
    die "cannot read chainId from $GENESIS"
  case "$id" in
    7777) echo devnet ;;
    9999) echo testnet ;;
    8888) die "$GENESIS is mainnet (chainId 8888); the faucet runs only on devnet / testnet" ;;
    *) die "unknown chainId $id in $GENESIS" ;;
  esac
}

# default_token: the PUSDT address from pq-usdt's deploy-result.json, if that
# deployment is for this genesis' chain and the contract exists on the node.
default_token() {
  [ -f "$TOKEN_DEPLOY" ] || return 0
  python3 - "$TOKEN_DEPLOY" "$GENESIS" "$RPC" <<'PY' || true
import json, sys, urllib.request
d = json.load(open(sys.argv[1]))
if str(d.get("chainId")) != str(json.load(open(sys.argv[2]))["chainId"]):
    sys.exit(0)
req = urllib.request.Request(sys.argv[3], json.dumps({"jsonrpc": "2.0", "id": 1, "method": "eth_getCode",
    "params": [d["address"], "latest"]}).encode(), {"Content-Type": "application/json"})
try:
    code = json.load(urllib.request.urlopen(req, timeout=5)).get("result") or "0x"
except Exception:
    sys.exit(0)
if len(code) > 2:
    print(d["address"])
PY
}

build() { # skipped when the binary is newer than every source file (BUILD=1 forces)
  if [ "${BUILD:-0}" != 1 ] && [ -x "$BIN" ] &&
     [ -z "$(find "$ROOT/cmd" "$ROOT/faucet" "$ROOT/go.mod" -newer "$BIN" -print -quit)" ]; then
    return 0
  fi
  echo "building $BIN ..."
  (cd "$ROOT" && GOPROXY=${GOPROXY:-https://goproxy.cn,direct} go build -buildvcs=false -o bin/ ./cmd/pqfaucet)
}

args() {
  choose_net_dir
  GENESIS=$(realpath -m "${GENESIS_SET:-$NET_DIR/genesis.json}")
  PASSWORD_FILE=$(realpath -m "${PASSWORD_FILE_SET:-$NET_DIR/password.txt}")
  [ -f "$GENESIS" ] || ask_file GENESIS "genesis file (genesis.json)" "set NET_DIR or GENESIS"
  NETWORK=$(network)

  KEY=${KEY:-$(first_key)}
  [ -f "$KEY" ] || ask_file KEY "faucet keystore file (UTC--...json)" "set NET_DIR or KEY"

  local pw_args=(--password-file "$PASSWORD_FILE") pw_src=$PASSWORD_FILE
  if [ ! -f "$PASSWORD_FILE" ]; then
    if [ -n "${PQ_PASSWORD+x}" ]; then
      pw_args=() pw_src="env PQ_PASSWORD"
    elif tty_ok; then
      echo "password file not found: $PASSWORD_FILE" >&2
      read -r -s -p "Enter the keystore password for $(basename "$KEY"): " PQ_PASSWORD </dev/tty || die "no input"
      echo >&2
      export PQ_PASSWORD
      pw_args=() pw_src="typed in"
    else
      die "password file $PASSWORD_FILE not found (set PASSWORD_FILE or PQ_PASSWORD)"
    fi
  fi
  PW_SRC=$pw_src

  local tok_args=()
  TOKEN_SRC=off
  case "$TOKEN" in
    none|off) ;;
    "") TOKEN=$(default_token)
        if [ -n "$TOKEN" ]; then TOKEN_SRC="$TOKEN (from $TOKEN_DEPLOY)"; fi ;;
    *) TOKEN_SRC=$TOKEN ;;
  esac
  if [ "$TOKEN_SRC" != off ]; then
    tok_args=(--token "$TOKEN" --token-amount "$TOKEN_AMOUNT")
    TOKEN_SRC="$TOKEN_SRC, $TOKEN_AMOUNT per claim"
  fi

  mkdir -p "$DATA"
  # shellcheck disable=SC2206
  CMD=("$BIN" --network "$NETWORK" --rpc "$RPC" --key "$KEY" "${pw_args[@]}" "${tok_args[@]}"
       --listen "$LISTEN" --state "$DATA/state.json" --explorer "$EXPLORER" $EXTRA_ARGS)
}

banner() {
  echo "network:  $NETWORK ($GENESIS)"
  echo "key:      $KEY"
  echo "password: $PW_SRC"
  echo "node:     $RPC"
  echo "token:    $TOKEN_SRC"
}

url() { echo "http://${LISTEN/0.0.0.0/127.0.0.1}"; }

cmd_start() {
  running && { echo "already running (pid $(cat "$PID")) at $(url)"; return 0; }
  build
  args
  banner
  launch
}

launch() { # start CMD in the background and wait until it answers
  mkdir -p "$DATA"
  nohup "${CMD[@]}" >>"$LOG" 2>&1 &
  echo $! >"$PID"
  for _ in $(seq 1 30); do # wait until it answers, or report why it exited
    if ! running; then
      tail -n 20 "$LOG" >&2
      rm -f "$PID"
      die "pqfaucet exited (log: $LOG)"
    fi
    curl -fs -m 2 "$(url)/healthz" >/dev/null 2>&1 && break
    sleep 1
  done
  echo "started (pid $(cat "$PID")): $(url)   log: $LOG"
}

# update: pull the latest code, then re-run the (possibly new) script for the
# rest, so bash never keeps executing a file that git just rewrote.
cmd_update() {
  cd "$ROOT"
  local old
  old=$(git rev-parse HEAD)
  echo "pulling $(git rev-parse --abbrev-ref HEAD) from $(git remote get-url origin) ..."
  git pull --ff-only --no-rebase ||
    die "git pull failed: local commits or edits conflict with the update; resolve them (git status) and rerun"
  exec "$ROOT/scripts/faucet.sh" _update2 "$old"
}

cmd_update2() {
  local old=$1 new
  cd "$ROOT"
  new=$(git rev-parse HEAD)
  if [ "$old" = "$new" ]; then
    echo "code already up to date ($(git log -1 --format='%h %s'))"
  else
    echo "updated $(git rev-parse --short "$old")..$(git rev-parse --short "$new"):"
    git log --format='  %h %s' "$old..$new"
  fi

  # Always rebuild (Go's build cache makes it quick; this also picks up changes
  # in ../pure-pq-chain), into a temporary file so a failed build leaves the old
  # binary in place. Builds are reproducible (no VCS stamp, so commits that
  # touch only docs or scripts give the same bytes): same bytes = no restart.
  echo "building $BIN ..."
  (cd "$ROOT" && GOPROXY=${GOPROXY:-https://goproxy.cn,direct} go build -buildvcs=false -o "$BIN.new" ./cmd/pqfaucet) ||
    { rm -f "$BIN.new"; die "build failed; the old binary and the running faucet are untouched"; }
  if [ -f "$BIN" ] && cmp -s "$BIN" "$BIN.new"; then
    rm -f "$BIN.new"
    echo "binary unchanged"
  else
    mv -f "$BIN.new" "$BIN"
    echo "binary updated"
  fi

  if ! running; then
    echo "faucet not running (no live pid in $PID); start it with: scripts/faucet.sh start"
    return 0
  fi
  local p; p=$(cat "$PID")
  mapfile -d '' -t CMD <"/proc/$p/cmdline"
  for i in "${!CMD[@]}"; do [ "${CMD[$i]}" = --listen ] && LISTEN=${CMD[$((i + 1))]}; done
  if cmp -s "$BIN" "/proc/$p/exe"; then # the running process is already this binary
    echo "faucet already runs this build; keeps running (pid $p) at $(url)"
    return 0
  fi
  # Restart with exactly the arguments it was started with.
  CMD[0]=$BIN
  local a has_pw=0
  for a in "${CMD[@]}"; do [ "$a" = --password-file ] && has_pw=1; done
  if [ "$has_pw" = 0 ] && [ -z "${PQ_PASSWORD+x}" ]; then
    tty_ok || die "the faucet was started without --password-file; set PQ_PASSWORD to restart it"
    read -r -s -p "Keystore password (the faucet was started without a password file): " PQ_PASSWORD </dev/tty || die "no input"
    echo >&2
    export PQ_PASSWORD
  fi
  echo "restarting (pid $p) with the same arguments ..."
  cmd_stop
  launch
}

cmd_run() {
  build
  args
  banner
  exec "${CMD[@]}"
}

cmd_stop() {
  if ! running; then echo "not running"; rm -f "$PID"; return 0; fi
  local p; p=$(cat "$PID")
  kill "$p"
  for _ in $(seq 1 20); do kill -0 "$p" 2>/dev/null || break; sleep 0.5; done
  kill -0 "$p" 2>/dev/null && kill -9 "$p"
  rm -f "$PID"
  echo "stopped"
}

cmd_status() {
  if ! running; then echo "not running"; return 1; fi
  echo "running (pid $(cat "$PID")): $(url)"
  curl -fs -m 5 "$(url)/api/info" | python3 -c 'import json,sys
i=json.load(sys.stdin)
print("network:  %s (chain %s)" % (i["network"], i["chainId"]))
print("address:  %s" % i["address"])
print("balance:  %s %s" % (i.get("balance", "node unreachable"), i["symbol"]))
print("per claim: %s %s, block %s" % (i["amount"], i["symbol"], i.get("blockNumber", "-")))
t = i.get("token")
if t:
    print("token:    %s %s, %s per claim, faucet holds %s" % (t["symbol"], t["address"], t["amount"], t.get("balance", "?")))' ||
    echo "(not answering on $(url))"
}

case "${1:-}" in
  start) cmd_start ;;
  run) cmd_run ;;
  stop) cmd_stop ;;
  restart) cmd_stop; cmd_start ;;
  status) cmd_status ;;
  update) cmd_update ;;
  _update2) cmd_update2 "${2:?}" ;;
  logs) exec tail -n 50 -f "$LOG" ;;
  *) sed -n '2,24p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
exit
