"use strict";

const $ = (id) => document.getElementById(id);
let info = null;

// --- SHA-256 (synchronous; crypto.subtle is async and far too slow per call for hashcash) ---
const K = new Uint32Array([
  0x428a2f98,0x71374491,0xb5c0fbcf,0xe9b5dba5,0x3956c25b,0x59f111f1,0x923f82a4,0xab1c5ed5,
  0xd807aa98,0x12835b01,0x243185be,0x550c7dc3,0x72be5d74,0x80deb1fe,0x9bdc06a7,0xc19bf174,
  0xe49b69c1,0xefbe4786,0x0fc19dc6,0x240ca1cc,0x2de92c6f,0x4a7484aa,0x5cb0a9dc,0x76f988da,
  0x983e5152,0xa831c66d,0xb00327c8,0xbf597fc7,0xc6e00bf3,0xd5a79147,0x06ca6351,0x14292967,
  0x27b70a85,0x2e1b2138,0x4d2c6dfc,0x53380d13,0x650a7354,0x766a0abb,0x81c2c92e,0x92722c85,
  0xa2bfe8a1,0xa81a664b,0xc24b8b70,0xc76c51a3,0xd192e819,0xd6990624,0xf40e3585,0x106aa070,
  0x19a4c116,0x1e376c08,0x2748774c,0x34b0bcb5,0x391c0cb3,0x4ed8aa4a,0x5b9cca4f,0x682e6ff3,
  0x748f82ee,0x78a5636f,0x84c87814,0x8cc70208,0x90befffa,0xa4506ceb,0xbef9a3f7,0xc67178f2]);
const W = new Uint32Array(64);

// Returns the first 32-bit word of SHA-256(bytes[0:len]); buf must have room for padding.
function sha256First(buf, len) {
  const total = ((len + 9 + 63) >> 6) << 6;
  buf.fill(0, len, total);
  buf[len] = 0x80;
  const bits = len * 8;
  buf[total - 4] = bits >>> 24; buf[total - 3] = bits >>> 16; buf[total - 2] = bits >>> 8; buf[total - 1] = bits;
  let h0=0x6a09e667,h1=0xbb67ae85,h2=0x3c6ef372,h3=0xa54ff53a,h4=0x510e527f,h5=0x9b05688c,h6=0x1f83d9ab,h7=0x5be0cd19;
  for (let off = 0; off < total; off += 64) {
    for (let i = 0; i < 16; i++) {
      const j = off + i * 4;
      W[i] = (buf[j] << 24) | (buf[j + 1] << 16) | (buf[j + 2] << 8) | buf[j + 3];
    }
    for (let i = 16; i < 64; i++) {
      const a = W[i - 15], b = W[i - 2];
      const s0 = ((a >>> 7) | (a << 25)) ^ ((a >>> 18) | (a << 14)) ^ (a >>> 3);
      const s1 = ((b >>> 17) | (b << 15)) ^ ((b >>> 19) | (b << 13)) ^ (b >>> 10);
      W[i] = (W[i - 16] + s0 + W[i - 7] + s1) | 0;
    }
    let a=h0,b=h1,c=h2,d=h3,e=h4,f=h5,g=h6,h=h7;
    for (let i = 0; i < 64; i++) {
      const S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7));
      const t1 = (h + S1 + ((e & f) ^ (~e & g)) + K[i] + W[i]) | 0;
      const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10));
      const t2 = (S0 + ((a & b) ^ (a & c) ^ (b & c))) | 0;
      h = g; g = f; f = e; e = (d + t1) | 0; d = c; c = b; b = a; a = (t1 + t2) | 0;
    }
    h0=(h0+a)|0; h1=(h1+b)|0; h2=(h2+c)|0; h3=(h3+d)|0; h4=(h4+e)|0; h5=(h5+f)|0; h6=(h6+g)|0; h7=(h7+h)|0;
  }
  return h0 >>> 0;
}

// Finds n such that SHA-256(challenge + ":" + n) has `bits` leading zero bits (bits <= 32).
// Works in slices so the page stays responsive.
function solve(challenge, bits, onProgress) {
  const prefix = new TextEncoder().encode(challenge + ":");
  const buf = new Uint8Array(prefix.length + 20 + 72);
  buf.set(prefix);
  const limit = bits >= 32 ? 1 : 2 ** (32 - bits); // first word must be < limit
  let n = 0;
  return new Promise((resolve) => {
    const step = () => {
      const end = n + 50000;
      for (; n < end; n++) {
        const s = String(n);
        for (let i = 0; i < s.length; i++) buf[prefix.length + i] = s.charCodeAt(i);
        if (sha256First(buf, prefix.length + s.length) < limit) return resolve(String(n));
      }
      onProgress(n);
      setTimeout(step, 0);
    };
    step();
  });
}

// --- UI ---
function say(text, cls, link) {
  const m = $("msg");
  m.className = "msg " + (cls || "");
  m.textContent = text;
  if (link) {
    m.append(" ");
    const a = document.createElement("a");
    a.href = link.href; a.textContent = link.text; a.target = "_blank"; a.rel = "noopener noreferrer";
    m.append(a);
  }
}

function duration(secs) {
  if (secs % 86400 === 0) return secs / 86400 === 1 ? "24 hours" : secs / 86400 + " days";
  if (secs % 3600 === 0) return secs / 3600 + (secs === 3600 ? " hour" : " hours");
  return Math.round(secs / 60) + " minutes";
}

async function api(path, opts) {
  const r = await fetch(path, opts);
  let body = {};
  try { body = await r.json(); } catch (_) {}
  if (!r.ok) throw new Error(body.error || "request failed (" + r.status + ")");
  return body;
}

// The selected asset: "coin" (PQC) or "token" (the configured ERC-20).
function asset() {
  const el = document.querySelector('input[name="asset"]:checked');
  return info && info.token && el ? el.value : "coin";
}

// Amount, symbol and empty flag of the selected asset.
function selected() {
  if (asset() === "token") return { amount: info.token.amount, symbol: info.token.symbol, empty: !!info.token.empty };
  return { amount: info.amount, symbol: info.symbol, empty: !!info.empty };
}

function render() {
  if (!info) return;
  const sel = selected();
  $("amt").textContent = sel.amount + " " + sel.symbol;
  const busy = $("go").dataset.busy === "1";
  $("go").disabled = busy || sel.empty || !!info.nodeError;
  if (!busy) {
    if (sel.empty) say("The faucet is out of " + sel.symbol + " right now.", "err");
    else if ($("msg").dataset.empty === "1") say("");
    $("msg").dataset.empty = sel.empty ? "1" : "";
  }
}

async function loadInfo() {
  try {
    info = await api("/api/info");
  } catch (e) {
    $("net").textContent = "Faucet unavailable";
    return;
  }
  $("net").textContent = info.network + " · chain ID " + info.chainId;
  $("f-amt").textContent = info.amount + " " + info.symbol;
  $("f-limit").textContent = info.unlimited ? "None (local access)" : "1 per address per " + duration(info.cooldownSecs);
  $("f-addr").textContent = info.address;
  $("f-bal").textContent = info.balance != null ? Number(info.balance).toLocaleString() + " " + info.symbol : "node unreachable";
  $("f-block").textContent = info.blockNumber != null ? "#" + info.blockNumber.toLocaleString() : "–";
  const t = info.token;
  $("assets").hidden = !t;
  document.querySelectorAll(".tok").forEach((el) => { el.hidden = !t; });
  if (t) {
    $("opt-coin").textContent = info.amount + " " + info.symbol;
    $("opt-token").textContent = t.amount + " " + t.symbol;
    $("f-tamt").textContent = t.amount + " " + t.symbol;
    $("f-tbal").textContent = t.balance != null ? Number(t.balance).toLocaleString() + " " + t.symbol : "–";
    $("f-taddr").textContent = t.address;
  }
  render();
}

async function watch(hash, link) {
  for (let i = 0; i < 60; i++) {
    await new Promise((r) => setTimeout(r, 2000));
    let st;
    try { st = await api("/api/tx/" + hash); } catch (_) { continue; }
    if (st.status === "success") {
      say("Received in block " + parseInt(st.blockNumber, 16).toLocaleString() + ".", "ok", link);
      loadInfo();
      return;
    }
    if (st.status === "failed") { say("The transfer failed on chain.", "err", link); return; }
  }
  say("Sent, but not confirmed yet. Check the transaction later.", "", link);
}

async function submit(ev) {
  ev.preventDefault();
  const address = $("addr").value.trim();
  if (!/^(0x)?[0-9a-fA-F]{40}$/.test(address)) { say("Enter a 0x address (40 hex digits).", "err"); return; }
  const btn = $("go");
  btn.disabled = true; btn.dataset.busy = "1";
  try {
    let challenge = "", nonce = "";
    if (info.powBits > 0) {
      const c = await api("/api/challenge?address=" + encodeURIComponent(address));
      challenge = c.challenge;
      say("Checking you're not a bot…");
      nonce = await solve(challenge, c.bits, () => {});
    }
    say("Signing the transfer with SLH-DSA…");
    const r = await api("/api/claim", {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ address, challenge, nonce, asset: asset() }),
    });
    const link = r.link ? { href: r.link, text: "View transaction" } : null;
    say("Sent " + r.amount + " " + (r.symbol || info.symbol) + ". Waiting for the next block… tx " + r.tx, "", link);
    await watch(r.tx, link);
  } catch (e) {
    say(e.message, "err");
  } finally {
    btn.dataset.busy = "";
    loadInfo();
  }
}

$("form").addEventListener("submit", submit);
document.querySelectorAll('input[name="asset"]').forEach((el) => el.addEventListener("change", render));
loadInfo();
setInterval(loadInfo, 15000);
