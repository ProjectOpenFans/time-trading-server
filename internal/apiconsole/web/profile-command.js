import {clientID} from "./conversation.js";
import {fileRequest, uploadFile} from "./files.js";

const base = "/api/profile/commands";
const localTime = new Intl.DateTimeFormat("zh-CN", {timeZone:"Asia/Shanghai", month:"numeric", day:"numeric", hour:"2-digit", minute:"2-digit", hour12:false});

export function setupProfileCommands(openBroker) {
  const el = id => document.getElementById("profile-command-" + id);
  const panel = el("panel"), body = el("body"), editor = el("editor"), input = el("input");
  const receipt = el("receipt"), undo = el("undo"), handoff = el("handoff");
  let version = 0, timer, undoID, source, requestID, uploaded = new WeakMap();

  function showValuation(listing) {
    const states = {pending:"指导价更新中", failed:"指导价暂时无法更新", unavailable:"暂无指导价"};
    el("valuation").textContent = states[listing.valuation_status] ||
      (listing.hourly_valuation ? "本人指导价 ¥" + listing.hourly_valuation.suggested_hourly_rate_cents / 100 + "/时" : "暂无指导价");
  }

  async function followQuote(v) {
    if (!panel.open || v !== version) return;
    try {
      const {data} = await fileRequest("/api/listing");
      if (v !== version) return;
      showValuation(data.listing);
      if (data.listing.valuation_status === "pending") timer = setTimeout(() => followQuote(v), 2500);
    } catch (error) { if (v === version) el("valuation").textContent = error.message; }
  }

  async function refresh() {
    const v = version;
    clearTimeout(timer);
    const now = Date.now();
    const window = new URLSearchParams({from:new Date(now).toISOString(), to:new Date(now + 7*86400000).toISOString()});
    const [{data:{profile}}, {data:{listing}}, {data:{calendar}}] = await Promise.all([
      fileRequest("/api/profile"), fileRequest("/api/listing"), fileRequest("/api/calendar?" + window)
    ]);
    if (v !== version) return;
    const summary = el("summary");
    const line = (label, value) => {
      const p = document.createElement("p");
      p.textContent = label + "　" + value;
      summary.append(p);
    };
    summary.replaceChildren();
    const avatar = document.createElement("img");
    avatar.width = 40; avatar.alt = "本人头像"; avatar.src = profile.avatar;
    summary.append(avatar);
    line(profile.nickname, "@" + profile.handle + " · " + profile.city + " · " + (profile.gender === "male" ? "男" : "女"));
    line("简介", listing.bio || "未填写");
    line("公开标签", listing.tags.join("、"));
    line("挂牌时价", "¥" + listing.expected_hourly_rate_cents / 100 + "/时");
    line("私密交易倾向", listing.trading_preferences.join("、") || "未填写");
    line("照片及作品", listing.attachments.map((f, i) => (i + 1) + ". " + f.name).join("、") || "未添加");
    line("未来七天可约", calendar.available_slots?.map(s => localTime.format(new Date(s.start_at)) + " 至 " + localTime.format(new Date(s.end_at))).join("、") || "暂无时段");
    showValuation(listing);
    editor.hidden = false;
    if (listing.valuation_status === "pending" && panel.open) timer = setTimeout(() => followQuote(v), 2500);
  }

  async function task(fn) {
    if (body.inert) return;
    const v = version;
    body.inert = true;
    try { await fn(v); }
    catch (error) { if (v === version) receipt.textContent = error.message; }
    finally { if (v === version) body.inert = false; }
  }

  async function selectedIDs() {
    const ids = [];
    for (const purpose of ["avatar", "portfolio"]) {
      for (const file of el(purpose).files) {
        if (!uploaded.has(file)) uploaded.set(file, (await uploadFile(file, purpose)).file_id);
        ids.push(uploaded.get(file));
      }
    }
    return ids;
  }

  function show(result, text) {
    receipt.textContent = result.receipt;
    source = text;
    handoff.hidden = !result.handoff;
    if (result.status === "applied" || result.status === "undone") {
      undoID = result.undo_id;
      undo.hidden = !undoID;
      if (result.status === "applied") {
        input.value = ""; el("avatar").value = ""; el("portfolio").value = "";
      }
    }
    requestID = undefined;
  }

  function submit() {
    const text = input.value.trim();
    if (!text) { input.focus(); return; }
    return task(async v => {
      const ids = await selectedIDs();
      if (v !== version) return;
      requestID ??= clientID();
      const {data} = await fileRequest(base, "POST", {client_command_id:requestID, text, ...(ids.length ? {selected_file_ids:ids} : {})});
      if (v !== version) return;
      show(data, text);
      if (data.status !== "reminder") await refresh();
    });
  }
  el("send").onclick = submit;
  editor.oninput = () => { requestID = undefined; };
  input.onkeydown = e => {
    if (e.key === "Enter" && !e.isComposing && !e.shiftKey) { e.preventDefault(); void submit(); }
  };
  undo.onclick = () => task(async v => {
    const {data} = await fileRequest(base + "/undo", "POST", {client_command_id:undoID});
    if (v !== version) return;
    show(data, ""); await refresh();
  });
  handoff.onclick = () => task(async v => {
    const {data} = await fileRequest("/api/conversations", "POST", {scene:"time_listing"});
    if (v === version) { panel.open = false; openBroker(data, source); }
  });
  panel.ontoggle = () => {
    if (panel.open) void task(refresh);
    else clearTimeout(timer);
  };
  return {
    reset() {
      version++; clearTimeout(timer); uploaded = new WeakMap();
      requestID = undefined; undoID = undefined; source = "";
      body.inert = false; editor.hidden = true; undo.hidden = true; handoff.hidden = true;
      input.value = ""; el("avatar").value = ""; el("portfolio").value = "";
      receipt.textContent = ""; el("summary").replaceChildren(); el("valuation").textContent = "";
      if (panel.open) void task(refresh);
    },
    refresh() { if (panel.open) void task(refresh); }
  };
}
