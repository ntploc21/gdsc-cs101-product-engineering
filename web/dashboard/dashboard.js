// dashboard.js — the feature-flag admin UI.
//
// Two data sources:
//  * the flag config + analytics come from the backend API;
//  * the bucket grid and per-user variants are computed IN THE BROWSER using
//    bucket.js, so they update instantly as you drag the slider (no network).

const FLAG_KEY = "new-button-color";
const API = "";
const $ = (id) => document.getElementById(id);

let flag = { key: FLAG_KEY, enabled: true, rolloutPercentage: 30, allowlist: [], blocklist: [] };
let users = []; // [{id, bucket}]

// --- API ---------------------------------------------------------------------

async function loadFlag() {
  const res = await fetch(`${API}/api/flags/${FLAG_KEY}`);
  if (res.ok) flag = await res.json();
}

async function saveFlag() {
  const allowDecrease = $("allow-decrease").checked;
  const res = await fetch(`${API}/api/flags/${FLAG_KEY}`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      enabled: flag.enabled,
      rolloutPercentage: flag.rolloutPercentage,
      allowlist: flag.allowlist || [],
      blocklist: flag.blocklist || [],
      allowDecrease,
      actor: "admin",
    }),
  });

  // Guardrail: the server refuses to lower a live flag's % unless we acknowledge
  // it. Snap the UI back to the server's truth and point the operator at the box.
  if (res.status === 409) {
    toast("Reducing % is blocked — tick “Allow reducing %” to confirm");
    await loadFlag();
    renderFlagDependent();
    return;
  }

  // The acknowledgement is one-shot: clear it so the next ramp-down is just as
  // deliberate as this one.
  if (allowDecrease) $("allow-decrease").checked = false;

  toast(`Saved · ${flag.enabled ? flag.rolloutPercentage + "%" : "OFF"}`);
  await loadHistory(); // reflect the change in the audit log immediately
}

async function loadUsers() {
  const res = await fetch(`${API}/api/counters`);
  if (!res.ok) return;
  const counters = await res.json();
  users = counters.map((c) => ({ id: c.id, bucket: bucketFor(FLAG_KEY, c.id) }));
  users.sort((a, b) => a.bucket - b.bucket);
}

async function loadAnalytics() {
  const res = await fetch(`${API}/api/flags/${FLAG_KEY}/analytics`);
  if (res.ok) renderAnalytics(await res.json());
}

async function loadHistory() {
  const res = await fetch(`${API}/api/flags/${FLAG_KEY}/history`);
  if (res.ok) renderHistory(await res.json());
}

// --- rendering ---------------------------------------------------------------

function renderControls() {
  $("flag-key").textContent = flag.key;
  $("flag-desc").textContent = flag.description || "";
  if (flag.updatedAt) {
    $("flag-updated").textContent = "updated " + new Date(flag.updatedAt).toLocaleTimeString();
  }
  $("enabled-toggle").checked = flag.enabled;
  $("rollout-slider").value = flag.rolloutPercentage;
  $("pct-value").textContent = flag.rolloutPercentage;

  // Only overwrite the targeting inputs when they're not being edited, so we
  // don't yank text out from under the user mid-typing.
  const al = $("allowlist-input");
  const bl = $("blocklist-input");
  if (document.activeElement !== al) al.value = (flag.allowlist || []).join(", ");
  if (document.activeElement !== bl) bl.value = (flag.blocklist || []).join(", ");
}

function renderGrid() {
  const grid = $("bucket-grid");
  grid.innerHTML = "";

  // A bucket can hold MANY counters (100 buckets, unbounded users -> collisions),
  // so map each bucket to the FULL list of ids, not just the last one.
  const byBucket = {};
  users.forEach((u) => { (byBucket[u.bucket] ||= []).push(u.id); });

  for (let i = 0; i < 100; i++) {
    const cell = document.createElement("div");
    const ids = byBucket[i] || [];

    // The square represents this 1% bucket's rollout state. With a single known
    // user we mirror their full evaluation (so allow/blocklist flips the square);
    // with several we fall back to the plain rollout rule for the bucket.
    const lit = ids.length === 1
      ? variantFor(flag, ids[0]) === "new"
      : flag.enabled && i < flag.rolloutPercentage;
    cell.className = "bucket-cell" + (lit ? " on" : "");

    if (ids.length > 0) {
      cell.classList.add("user");
      // Targeting outline: green if anyone here is allowlisted, red if blocklisted.
      if (ids.some((id) => targetingFor(flag, id) === "allowed")) cell.classList.add("target-on");
      else if (ids.some((id) => targetingFor(flag, id) === "blocked")) cell.classList.add("target-off");
      // Label: 2 letters for a lone counter, otherwise the number in the bucket.
      cell.textContent = ids.length === 1 ? ids[0].slice(0, 2) : String(ids.length);
    }

    // Rich hover content (full ids + each variant), shown by the custom tooltip.
    cell.dataset.tip = tipFor(i, ids);
    grid.appendChild(cell);
  }
}

// tipFor builds the hover-tooltip HTML for one bucket: a heading plus one row per
// counter in it (full id, its variant, and any targeting override). Counter ids
// are constrained to [A-Za-z0-9_-] by the backend, so they're safe to inline.
function tipFor(bucket, ids) {
  const head = ids.length
    ? `Bucket ${bucket} · ${ids.length} counter${ids.length > 1 ? "s" : ""}`
    : `Bucket ${bucket} · no known counters`;

  const MAX = 12; // keep the tooltip a sane height
  const shown = ids.slice(0, MAX);
  const rows = shown.map((id) => {
    const v = variantFor(flag, id);
    const t = targetingFor(flag, id);
    const tag = t === "allowed" ? " · allowlist" : t === "blocked" ? " · blocklist" : "";
    return `<span class="tip-row"><span class="tip-dot ${v}"></span>${id} — ${v}${tag}</span>`;
  });
  if (ids.length > MAX) {
    rows.push(`<span class="tip-more">+ ${ids.length - MAX} more…</span>`);
  }
  return `<b>${head}</b>` + rows.join("");
}

function renderUsersTable() {
  const tbody = $("users-tbody");
  tbody.innerHTML = "";
  users.forEach((u) => {
    const variant = variantFor(flag, u.id);
    const tr = document.createElement("tr");
    tr.innerHTML = `
      <td class="mono">${u.id}</td>
      <td class="mono">${u.bucket}</td>
      <td><span class="badge ${variant}">${variant}</span></td>`;
    tbody.appendChild(tr);
  });
}

function renderAnalytics(a) {
  $("stat-users").textContent = a.uniqueUsers;
  $("stat-new").textContent = a.onNew;
  $("stat-old").textContent = a.onOld;
  $("stat-total").textContent = a.totalEvaluations;

  const total = a.onNew + a.onOld;
  const newPct = total ? Math.round((a.onNew / total) * 100) : 0;
  const bar = $("prop-bar");
  bar.querySelector(".seg-new").style.width = newPct + "%";
  bar.querySelector(".seg-old").style.width = (100 - newPct) + "%";
  bar.querySelector(".seg-new").textContent = newPct ? newPct + "% new" : "";
  bar.querySelector(".seg-old").textContent = 100 - newPct ? (100 - newPct) + "% old" : "";

  const tbody = $("recent-tbody");
  tbody.innerHTML = "";
  a.recent.forEach((r) => {
    const tr = document.createElement("tr");
    tr.innerHTML = `
      <td class="mono">${r.userId}</td>
      <td><span class="badge ${r.variant}">${r.variant}</span></td>
      <td class="muted">${new Date(r.evaluatedAt).toLocaleTimeString()}</td>`;
    tbody.appendChild(tr);
  });
}

function renderHistory(entries) {
  const tbody = $("history-tbody");
  tbody.innerHTML = "";
  if (!entries.length) {
    tbody.innerHTML = `<tr><td colspan="4" class="muted">No changes yet.</td></tr>`;
    return;
  }
  entries.forEach((e) => {
    const tr = document.createElement("tr");
    const when = new Date(e.changedAt).toLocaleTimeString();
    tr.innerHTML = `
      <td class="muted">${when}</td>
      <td class="mono">${e.actor}</td>
      <td>${e.summary}</td>
      <td></td>`;
    const btn = document.createElement("button");
    btn.className = "restore-btn ghost";
    btn.textContent = "Restore";
    btn.onclick = () => restore(e.id);
    tr.lastElementChild.appendChild(btn);
    tbody.appendChild(tr);
  });
}

async function restore(version) {
  const res = await fetch(`${API}/api/flags/${FLAG_KEY}/restore`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ version, actor: "admin" }),
  });
  if (res.ok) {
    flag = await res.json();
    renderFlagDependent();
    await loadHistory();
    toast(`Restored change #${version}`);
  }
}

// Redraw everything that depends on the flag config (instant, client-side).
function renderFlagDependent() {
  renderControls();
  renderGrid();
  renderUsersTable();
}

// --- interactions ------------------------------------------------------------

// A single floating tooltip for the bucket grid. We use event delegation on the
// grid so it keeps working even though renderGrid() rebuilds the cells every 2s.
function wireBucketTooltip() {
  const grid = $("bucket-grid");
  const tip = document.createElement("div");
  tip.className = "bucket-tip";
  document.body.appendChild(tip);

  const place = (e) => {
    const pad = 14;
    const r = tip.getBoundingClientRect();
    let x = e.clientX + pad;
    let y = e.clientY + pad;
    if (x + r.width > window.innerWidth) x = e.clientX - r.width - pad;
    if (y + r.height > window.innerHeight) y = e.clientY - r.height - pad;
    tip.style.left = x + "px";
    tip.style.top = y + "px";
  };

  grid.addEventListener("mouseover", (e) => {
    const cell = e.target.closest(".bucket-cell");
    if (!cell) return;
    tip.innerHTML = cell.dataset.tip || "";
    tip.classList.add("show");
    place(e);
  });
  grid.addEventListener("mousemove", (e) => {
    if (tip.classList.contains("show")) place(e);
  });
  grid.addEventListener("mouseleave", () => tip.classList.remove("show"));
}

function wire() {
  wireBucketTooltip();
  const slider = $("rollout-slider");
  // 'input' fires while dragging -> update UI live without hitting the server.
  slider.addEventListener("input", () => {
    flag.rolloutPercentage = Number(slider.value);
    $("pct-value").textContent = slider.value;
    renderGrid();
    renderUsersTable();
  });
  // 'change' fires on release -> persist to the backend.
  slider.addEventListener("change", saveFlag);

  $("enabled-toggle").addEventListener("change", async (e) => {
    flag.enabled = e.target.checked;
    renderFlagDependent();
    await saveFlag();
  });

  document.querySelectorAll(".preset-btn[data-pct]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      flag.rolloutPercentage = Number(btn.dataset.pct);
      flag.enabled = true;
      renderFlagDependent();
      await saveFlag();
    });
  });

  $("kill-btn").addEventListener("click", async () => {
    flag.enabled = false;
    renderFlagDependent();
    await saveFlag();
  });

  // Targeting inputs: parse the comma list on change (blur / Enter), then save.
  const parseInput = (el) => el.value.split(",").map((s) => s.trim()).filter(Boolean);
  $("allowlist-input").addEventListener("change", async (e) => {
    flag.allowlist = parseInput(e.target);
    renderFlagDependent();
    await saveFlag();
  });
  $("blocklist-input").addEventListener("change", async (e) => {
    flag.blocklist = parseInput(e.target);
    renderFlagDependent();
    await saveFlag();
  });
}

// --- toast -------------------------------------------------------------------

let toastTimer;
function toast(msg) {
  const t = $("toast");
  t.textContent = msg;
  t.classList.add("show");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => t.classList.remove("show"), 1800);
}

// --- boot --------------------------------------------------------------------

async function boot() {
  wire();
  await loadFlag();
  await loadUsers();
  renderFlagDependent();
  await loadAnalytics();
  await loadHistory();

  // Poll analytics + user list so the dashboard stays current.
  setInterval(async () => {
    await loadUsers();
    renderUsersTable();
    renderGrid();
    await loadAnalytics();
  }, 2000);
}

boot();
