import {clientID, sellerSaved} from "./conversation.js";
import {parseLLMJSON} from "./llm.js";

function button(text, click) {
  const element = document.createElement("button");
  element.type = "button";
  element.textContent = text;
  element.onclick = click;
  return element;
}

function inputLabel(text, input) {
  const label = document.createElement("label");
  label.append(text, input);
  return label;
}

export function setupHomePanel({showProfile, showConversation, startListing, register, showExchange}) {
  const byID = id => document.getElementById("home-" + id);
  const panel = byID("panel");
  const body = panel.querySelector(".details-body");
  const rows = byID("rows");
  const intake = byID("intake");
  const input = byID("input");
  const status = byID("status");
  const targetButton = byID("target");
  const sideButtons = panel.querySelectorAll("[data-home-side]");
  let side = "buy";
  let viewer;
  let target;
  let sellPool = [];
  let poolUntil = 0;
  let handoff;
  let guestListing;
  let controller;

  function stopRequest() {
    controller?.abort();
    body.inert = false;
    byID("next").disabled = false;
  }

  function clearTarget() {
    target = null;
    targetButton.hidden = true;
    targetButton.textContent = "";
  }

  function clearComposer() {
    clearTarget();
    handoff = null;
    input.value = "";
    intake.replaceChildren();
    rows.replaceChildren();
    status.textContent = "";
  }

  function task(label, work, loadingIdeas = false) {
    controller?.abort();
    const current = new AbortController();
    controller = current;
    body.inert = !loadingIdeas;
    byID("next").disabled = loadingIdeas;
    status.textContent = label;
    async function request(path, method = "GET", data) {
      const options = {method, signal: current.signal, credentials: "same-origin"};
      if (data !== undefined) {
        options.headers = {"Content-Type": "application/json"};
        options.body = JSON.stringify(data);
      }
      const response = await fetch(path, options);
      const result = parseLLMJSON(await response.text());
      current.signal.throwIfAborted();
      if (path === "/api/profile" && response.status === 401) return null;
      showExchange(method, path, data, response.status, result);
      if (!response.ok) throw new Error(result.message || "请求失败");
      return result;
    }
    return work(request).then(() => {
      if (!current.signal.aborted) status.textContent = "";
    }).catch(error => {
      if (!current.signal.aborted) status.textContent = error.message;
    }).finally(() => {
      if (controller === current) {
        body.inert = false;
        byID("next").disabled = false;
      }
    });
  }

  async function identify(request) {
    const result = await request("/api/profile");
    const profile = result?.profile;
    const next = {id: profile ? JSON.stringify(profile.user_id) : "guest", listed: !!profile?.has_listed, city: profile?.city || ""};
    if (viewer && (next.id !== viewer.id || next.listed !== viewer.listed)) {
      sellPool = [];
      clearComposer();
    }
    viewer = next;
    return next;
  }

  function visitKey(id = viewer.id, direction = side) {
    return ["home-inspirations", id, direction].join("/");
  }

  function display(items) {
    rows.replaceChildren();
    for (const item of items) {
      const row = document.createElement("div");
      row.className = "home-row";
      if (item.target) {
        const person = button(item.target.nickname, () => showProfile(item.target.user_id));
        if (item.target.avatar) {
          const avatar = document.createElement("img");
          avatar.src = item.target.avatar;
          avatar.alt = "";
          person.prepend(avatar);
        }
        row.append(person);
      }
      row.append(button(item.target?.bio || item.text, () => {
        clearTarget();
        if (item.target) {
          target = item.target;
          targetButton.textContent = "@" + target.handle + " ×";
          targetButton.hidden = false;
        }
        input.value = item.text;
        handoff = null;
        intake.replaceChildren();
        input.focus();
      }));
      rows.append(row);
    }
  }

  function visit(key = visitKey()) {
    return parseLLMJSON(sessionStorage.getItem(key) || '{"recent":[],"seen_user_ids":[]}');
  }

  function rememberMessage(text) {
    const history = visit();
    const recent = Array.from(text.trim()).slice(0, 100).join("");
    if (recent && !history.recent.includes(recent)) {
      history.recent.push(recent);
      sessionStorage.setItem(visitKey(), JSON.stringify(history));
    }
  }

  function inheritGuestVisit() {
    for (const direction of ["buy", "sell"]) {
      const guest = visit(visitKey("guest", direction));
      const key = visitKey(viewer.id, direction);
      const own = visit(key);
      const seen = new Set([...guest.seen_user_ids, ...own.seen_user_ids].map(id => JSON.stringify(id)));
      sessionStorage.setItem(key, JSON.stringify({
        recent: [...new Set([...guest.recent, ...own.recent])],
        seen_user_ids: Array.from(seen, value => parseLLMJSON(value))
      }));
    }
  }

  function showBatch(items, history) {
    for (const item of items) {
      history.recent.push(item.text);
      if (item.target) history.seen_user_ids.push(item.target.user_id);
    }
    sessionStorage.setItem(visitKey(), JSON.stringify(history));
    display(items);
  }

  function refresh() {
    if (side === "sell" && viewer && sellPool.length && Date.now() < poolUntil) {
      showBatch(sellPool.splice(0, 4), visit());
      return;
    }
    return task("正在取灵感…", async request => {
      await identify(request);
      const history = visit();
      const conditions = {side, recent: history.recent};
      if (side === "buy") conditions.seen_user_ids = history.seen_user_ids;
      const batch = await request("/api/home/inspirations", "POST", conditions);
      viewer.listed = batch.has_listed;
      if (side === "sell") {
        sellPool = batch.items.slice(4);
        poolUntil = (Math.floor(Date.now() / 3600000) + 1) * 3600000;
      }
      showBatch(batch.items.slice(0, 4), history);
    }, true);
  }

  function reviewListing(result, container, isConfirmed) {
    let tags;
    const pending = result.prefill || {};
    const rate = document.createElement("input");
    rate.type = "text";
    rate.inputMode = "numeric";
    rate.pattern = "[1-9][0-9]*";
    rate.required = true;
    let ownRate = pending.expected_hourly_rate_cents != null;
    const wholeYuan = cents => (BigInt(JSON.stringify(cents)) / 100n).toString();
    if (ownRate) rate.value = wholeYuan(pending.expected_hourly_rate_cents);
    rate.addEventListener("input", () => { ownRate = true; });
    const prefs = document.createElement("textarea");
    prefs.value = (pending.trading_preferences || []).join("\n");
    const slots = document.createElement("div");
    const selected = [];
    function addSlot(weekly, value = {}) {
      const row = document.createElement("div");
      const fields = ["start_at", "end_at"].map((key, index) => {
        const el = document.createElement("input");
        el.type = "datetime-local";
        el.required = true;
        if (value[key]) el.value = new Date(Date.parse(value[key]) + 8 * 3600000).toISOString().slice(0, 16);
        row.append(inputLabel((weekly ? "每周固定 · 首次" : "仅这一次 · ") + (index ? "结束" : "开始") + "（北京时间）", el));
        return el;
      });
      row.append(button("移除此时段", () => row.remove()));
      slots.append(row);
      selected.push({row, fields, weekly});
    }
    for (const slot of pending.weekly_availabilities || []) addSlot(true, slot);
    for (const slot of pending.one_time_availabilities || []) addSlot(false, slot);
    const summary = document.createElement("p");
    const suggestions = document.createElement("ul");
    container.append(summary, suggestions, inputLabel("公开挂牌价（元/时）", rate), slots,
      button("添加每周固定时段", () => addSlot(true)), button("添加单次时段", () => addSlot(false)),
      inputLabel("只给经纪人的接单倾向（每行一条）", prefs), button("核对资料并继续首次上架", () => {
        if (!isConfirmed()) { status.textContent = "标签或城市已修改，请先确认并重新估价。"; return; }
        if (!rate.reportValidity()) return;
        const availabilities = [];
        for (const {row, fields: [from, to], weekly} of selected) {
          if (!row.isConnected) continue;
          if (!from.reportValidity() || !to.reportValidity()) return;
          if (to.value <= from.value) { status.textContent = "结束时间须晚于开始时间。"; return; }
          const slot = {start_at: from.value + ":00+08:00", end_at: to.value + ":00+08:00"};
          if (weekly) slot.repeat = "weekly";
          availabilities.push(slot);
        }
        if (!availabilities.length) { status.textContent = "请添加至少一段可交易时间。"; return; }
        const draft = {text: result.text, tags, rate: parseLLMJSON(rate.value + "00"),
          preferences: prefs.value.split("\n").map(value => value.trim()).filter(Boolean), availabilities};
        if (viewer.id === "guest") { guestListing = draft; register(); } else { startListing(draft); }
      }));
    return (confirmed, quote) => {
      tags = confirmed;
      summary.textContent = "本人指导时价 ¥" + wholeYuan(quote.suggested_hourly_rate_cents) + "/时 · " + quote.explanation;
      const items = (quote.tag_suggestions || []).map(text => {
        const item = document.createElement("li");
        item.textContent = text;
        return item;
      });
      suggestions.replaceChildren(...items);
      suggestions.hidden = !items.length;
      if (!ownRate) rate.value = quote.suggested_hourly_rate_cents ? wholeYuan(quote.suggested_hourly_rate_cents) : "";
    };
  }

  function renderIntake(result, supplement = "") {
    intake.replaceChildren();
    const original = document.createElement("p");
    original.textContent = "上架原话　" + result.text;
    intake.append(original);
    if (result.question) {
      const extra = document.createElement("textarea");
      extra.maxLength = 2000;
      extra.value = supplement;
      intake.append(inputLabel(result.question, extra), button("补充并继续", () => {
        if (extra.value.trim()) void prepare(result.text, extra.value);
      }));
      extra.focus();
      return;
    }
    const tags = document.createElement("textarea");
    tags.value = result.suggested_tags.join("\n");
    const city = document.createElement("input");
    city.maxLength = 40;
    city.value = viewer?.city || "";
    const review = document.createElement("div");
    let updateQuote;
    let confirmedKey;
    const readTags = () => tags.value.split("\n").map(tag => tag.trim()).filter(Boolean);
    const currentKey = () => JSON.stringify([readTags(), city.value.trim()]);
    intake.append(inputLabel("待确认的估价标签（每行一条，可修改）", tags), inputLabel("估价城市（选填）", city), button("确认标签并估价", () => {
      const confirmed = readTags();
      if (!confirmed.length) {
        status.textContent = "请先填写一个职业或特长。";
        return;
      }
      void task("正在估价…", async request => {
        const place = city.value.trim();
        const quote = await request("/api/listing/valuation", "POST", {tags: confirmed, ...(place ? {city: place} : {})});
        confirmedKey = currentKey();
        if (!updateQuote) updateQuote = reviewListing(result, review, () => confirmedKey === currentKey());
        updateQuote(confirmed, quote);
      });
    }), review);
  }

  function prepare(text, supplement) {
    return task("正在准备首次上架…", async request => {
      const result = await request("/api/listing/intake", "POST", {text, supplement});
      renderIntake(result, supplement);
    });
  }

  function send() {
    const text = input.value;
    if (!text.trim()) {
      input.focus();
      return;
    }
    return task("正在带入流程…", async request => {
      const selected = target;
      const before = viewer;
      await identify(request);
      if (before && before.id !== viewer.id) throw new Error("账号已切换，请重新选择灵感。");
      if (side === "sell" && !viewer.listed) {
        const result = await request("/api/listing/intake", "POST", {text});
        rememberMessage(text);
        renderIntake(result);
        return;
      }
      const scene = side === "buy" ? "buy_request" : "time_listing";
      const targetID = selected?.user_id;
      const key = JSON.stringify([scene, text, targetID]);
      if (handoff?.key !== key) handoff = {key, action: clientID(), message: clientID()};
      if (!handoff.id) {
        const created = await request("/api/conversations", "POST", {scene});
        handoff.id = JSON.stringify(created.conversation.id);
      }
      const path = "/api/conversations/" + handoff.id;
      if (targetID && !handoff.bound) {
        await request(path + "/actions", "POST", {action: "edit_draft", client_action_id: handoff.action, data: {target_user_id: targetID}});
        handoff.bound = true;
      }
      const message = selected ? "@" + selected.handle + " " + text : text;
      const sent = await request(path + "/messages", "POST", {client_message_id: handoff.message, text: message});
      const id = handoff.id;
      const result = sellerSaved(sent) ? sent : await request(path);
      rememberMessage(text);
      clearComposer();
      panel.open = false;
      showConversation(id, result);
    });
  }

  for (const b of sideButtons) {
    b.onclick = () => {
      stopRequest();
      side = b.dataset.homeSide;
      clearComposer();
      byID("title").textContent = side === "buy" ? "买入任何人的一分钟" : "卖出你的一分钟";
      input.placeholder = side === "buy" ? "买谁的时间，做什么？" : "想怎么卖你的时间？";
      for (const choice of sideButtons) choice.setAttribute("aria-pressed", String(choice === b));
      void refresh();
    };
  }
  targetButton.onclick = clearTarget;
  byID("next").onclick = refresh;
  byID("send").onclick = send;
  panel.ontoggle = () => {
    if (panel.open && !rows.childElementCount) void refresh();
  };

  return {
    reset(keepGuestListing = false) {
      stopRequest();
      const claimGuest = keepGuestListing && viewer?.id === "guest";
      const carry = claimGuest ? guestListing : null;
      viewer = undefined;
      guestListing = null;
      sellPool = [];
      clearComposer();
      if (claimGuest) {
        void task("正在切换首页账号…", async request => {
          await identify(request);
          if (viewer.id === "guest") return;
          inheritGuestVisit();
          if (carry && !viewer.listed) startListing(carry);
          else if (panel.open) return refresh();
        });
      } else if (panel.open) {
        void refresh();
      }
    }
  };
}
