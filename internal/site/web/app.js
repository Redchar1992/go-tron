"use strict";

const $ = (id) => document.getElementById(id);

const ui = {
  selectedBlock: null,
  lastTickAt: Date.now(),
  activePreset: "perp_vault",
};

function fmtNum(n) {
  return Number(n || 0).toLocaleString("en-US");
}

function shortHash(h) {
  if (!h) return "--";
  return h.length > 18 ? `${h.slice(0, 10)}…${h.slice(-6)}` : h;
}

function fmtAge(tsMs) {
  if (!tsMs) return "--";
  const sec = Math.max(0, Math.round((Date.now() - tsMs) / 1000));
  if (sec < 60) return `${sec}s 前`;
  return `${Math.floor(sec / 60)}m 前`;
}

function shortType(t) {
  return String(t || "Tx")
    .replace("Contract", "")
    .replace("TriggerSmart", "TVMCall");
}

async function fetchLive() {
  try {
    const res = await fetch("/api/live", { cache: "no-store" });
    const d = await res.json();
    document.querySelectorAll("a[data-eco]").forEach((link) => {
      const url = d.links?.[link.dataset.eco];
      if (url) link.href = url;
    });
    ui.lastTickAt = Date.now();

    const head = d.headBlock || 0;
    const lag = d.lag;
    $("kpiHead").textContent = head ? `#${fmtNum(head)}` : "#--";
    $("kpiHash").textContent = shortHash(d.headHash);

    const lagEl = $("kpiLag");
    if (lag === 0) {
      lagEl.textContent = "LAG 0 · 已追平";
      lagEl.className = "status-tag ok";
      $("livePillText").textContent = `Nile #${fmtNum(head)} · LAG 0`;
    } else if (typeof lag === "number") {
      lagEl.textContent = `LAG ${lag}`;
      lagEl.className = lag <= 3 ? "status-tag ok" : "status-tag warn";
      $("livePillText").textContent = `Nile #${fmtNum(head)} · LAG ${lag}`;
    } else {
      lagEl.textContent = d.ok ? "同步中" : "离线";
      lagEl.className = d.ok ? "status-tag ok" : "status-tag warn";
      $("livePillText").textContent = head ? `Nile #${fmtNum(head)}` : "离线";
    }

    if (d.process && d.process.available) {
      const mb = d.process.rssMb.toFixed(1);
      $("kpiRss").textContent = `${mb} MB`;
      $("heroRssHighlight").textContent = `${mb} MB`;
      $("benchGoRss").textContent = `${mb} MB`;
      $("kpiCpu").textContent = `CPU ${d.process.cpuPct.toFixed(1)}%`;
      $("kpiUptime").textContent = `运行 ${d.process.uptime}`;
    } else {
      $("kpiRss").textContent = "~96 MB";
      $("kpiCpu").textContent = "Pebble 模式";
    }

    const p = d.protocols || {};
    setProto("protoHttp", p.http && p.http.ok, "LIVE");
    setProto("protoEvm", p.evm && p.evm.ok, p.evm && p.evm.latencyMs != null ? `${p.evm.latencyMs}ms` : "LIVE");
    setProto("protoGrpc", p.grpc && p.grpc.ok, "LIVE");

    if (p.evm && p.evm.chainId) $("kpiChainId").textContent = p.evm.chainId;
    if (p.evm && p.evm.clientVersion) {
      $("footerClient").textContent = `web3_clientVersion: ${p.evm.clientVersion}`;
    }

    renderBlocks(d.recentBlocks || []);
    $("lastSyncText").textContent = `更新于 ${new Date().toLocaleTimeString()}`;

    if (ui.selectedBlock === null && d.recentBlocks && d.recentBlocks.length > 0) {
      selectBlock(d.recentBlocks[0].number);
    }
  } catch {
    $("livePillText").textContent = "节点未连接";
  }
}

function setProto(id, ok, okText) {
  const el = $(id);
  el.textContent = ok ? okText : "DOWN";
  el.className = ok ? "proto-badge" : "proto-badge down";
}

function renderBlocks(blocks) {
  const tbody = $("blocksTbody");
  if (!blocks.length) {
    tbody.innerHTML = '<tr><td colspan="6" class="empty-cell">暂无区块数据</td></tr>';
    return;
  }
  tbody.innerHTML = blocks.map((b) => {
    const types = Object.entries(b.contractTypes || {})
      .sort((a, c) => c[1] - a[1])
      .slice(0, 2)
      .map(([k, v]) => `<span class="type-chip">${shortType(k)} ×${v}</span>`)
      .join("") || '<span class="muted">空块</span>';
    const sel = ui.selectedBlock === b.number ? "selected" : "";
    return `
      <tr class="${sel}" data-block="${b.number}">
        <td class="mono"><b>#${fmtNum(b.number)}</b></td>
        <td class="mono muted">${shortHash(b.hash)}</td>
        <td class="mono">${b.txCount}</td>
        <td>${types}</td>
        <td class="mono muted">${b.witness || "--"}</td>
        <td class="muted">${fmtAge(b.timestamp)}</td>
      </tr>`;
  }).join("");

  tbody.querySelectorAll("tr[data-block]").forEach((tr) => {
    tr.onclick = () => selectBlock(Number(tr.dataset.block));
  });
}

async function selectBlock(num) {
  ui.selectedBlock = num;
  document.querySelectorAll("#blocksTbody tr[data-block]").forEach((tr) => {
    tr.classList.toggle("selected", Number(tr.dataset.block) === num);
  });
  $("inspTitle").textContent = `区块 #${fmtNum(num)}`;
  $("inspMeta").textContent = "读取中…";
  try {
    const res = await fetch(`/api/block?num=${num}`, { cache: "no-store" });
    const d = await res.json();
    if (!res.ok) throw new Error(d.error || `HTTP ${res.status}`);
    const s = d.summary;
    const txs = d.transactions || [];
    $("inspMeta").textContent = `${txs.length} 笔交易`;
    const scanUrl = `https://nile.tronscan.org/#/block/${s.number}`;
    const listHtml = txs.length
      ? `<div class="tx-list">${txs.slice(0, 30).map((tx) => `
          <div class="tx-row">
            <span><span class="mono muted">#${tx.index}</span> <b>${tx.contractType}</b></span>
            <span class="status-tag ${tx.result === "SUCCESS" ? "ok" : "warn"}">${tx.result}</span>
          </div>`).join("")}</div>`
      : '<div class="insp-placeholder">该区块无交易</div>';
    $("inspBody").innerHTML = `
      <div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:10px;font-size:12px;">
        <span class="mono muted">${shortHash(s.hash)}</span>
        <a class="ext-link" href="${scanUrl}" target="_blank" rel="noopener">TronScan 核验 ↗</a>
      </div>
      ${listHtml}`;
  } catch (e) {
    $("inspMeta").textContent = "读取失败";
    $("inspBody").innerHTML = `<div class="insp-placeholder">${e.message}</div>`;
  }
}

async function runProbe(preset) {
  ui.activePreset = preset;
  document.querySelectorAll(".probe-btn").forEach((b) => {
    b.classList.toggle("active", b.dataset.preset === preset);
  });
  $("probeTitle").textContent = "正在直连 go-tron 执行实测查询…";
  $("probeLatency").hidden = true;
  $("probeTronscan").hidden = true;
  try {
    const res = await fetch("/api/probe", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ preset }),
    });
    const d = await res.json();
    if (!res.ok) throw new Error(d.error || `HTTP ${res.status}`);
    $("probeTitle").textContent = d.title || preset;
    $("probeLatency").textContent = `${d.latencyMs} ms`;
    $("probeLatency").hidden = false;
    if (d.tronscanUrl) {
      $("probeTronscan").href = d.tronscanUrl;
      $("probeTronscan").hidden = false;
    }
    $("probeHighlights").innerHTML = (d.highlights || []).map((h) => `
      <div class="hl-box"><label>${h.label}</label><b>${h.value}</b></div>`).join("");
    $("probeRaw").textContent = JSON.stringify(d.raw, null, 2);
  } catch (e) {
    $("probeTitle").textContent = `探针执行失败: ${e.message}`;
    $("probeHighlights").innerHTML = "";
    $("probeRaw").textContent = "{}";
  }
}

document.querySelectorAll(".probe-btn").forEach((btn) => {
  btn.onclick = () => runProbe(btn.dataset.preset);
});

$("refreshBtn").onclick = fetchLive;
$("copyCliBtn").onclick = async () => {
  try {
    await navigator.clipboard.writeText($("cliSnippet").textContent);
    $("copyCliBtn").textContent = "已复制";
    setTimeout(() => ($("copyCliBtn").textContent = "复制命令"), 1600);
  } catch {}
};

// Smooth 3-second heartbeat bar synced to live polling
setInterval(() => {
  const pct = Math.min(100, ((Date.now() - ui.lastTickAt) / 3000) * 100);
  $("heartbeatFill").style.width = `${pct}%`;
}, 200);

fetchLive();
runProbe("perp_vault");
setInterval(fetchLive, 3000);
