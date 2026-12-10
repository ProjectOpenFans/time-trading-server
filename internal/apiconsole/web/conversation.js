import {uploadFile} from "./files.js";
import {parseLLMJSON} from "./llm.js";

export function clientID() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, "0")).join("");
}

function element(tag, text = "") {
  const node = document.createElement(tag);
  node.textContent = text;
  return node;
}

function button(label, click) {
  const node = element("button", label);
  node.type = "button";
  node.addEventListener("click", click);
  return node;
}

function prependTargetAvatar(node, url) {
  if (!url) return;
  const avatar = element("img");
  avatar.className = "conversation-target-avatar";
  avatar.alt = "对手方头像";
  avatar.referrerPolicy = "no-referrer";
  avatar.src = url;
  node.prepend(avatar);
}

function section(title, open = false) {
  const node = element("details");
  node.className = "conversation-card";
  node.open = open;
  node.append(element("summary", title));
  return node;
}

function input(root, label, value = "", name = "", type = "text") {
  const wrapper = element("label", label);
  const node = element(type === "textarea" ? "textarea" : "input");
  if (type !== "textarea") node.type = type;
  node.value = value ?? "";
  if (name) node.dataset.field = name;
  wrapper.append(node);
  root.append(wrapper);
  return node;
}

const numberText = value => value == null ? "" : JSON.stringify(value);
const beijing = new Intl.DateTimeFormat("zh-CN", {timeZone: "Asia/Shanghai", year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hourCycle: "h23"});
const localInput = date => date ? new Date(Date.parse(date) + 8 * 3600000).toISOString().slice(0, 16) : "";
const timeRange = slot => beijing.format(new Date(slot.start_at)) + " — " + beijing.format(new Date(slot.end_at));
const dateStates = {unavailable: "关闭", available: "开放", inherit: "恢复原排班"};
const overrideLabel = slot => timeRange(slot) + " · " + dateStates[slot.state];
const priceNames = {duration_minutes: "时长（分钟）", hourly_rate_cents: "时价（分/小时）", expected_total_price_cents: "总价（分）"};
const draftNames = {title: "标题", details: "详情", counterparty_requirements: "想找谁（仅买家和经纪人可见）", meeting_mode: "交易方式", location: "线下地点", private_notes: "买家私密备注"};
const actionNames = {edit_draft: "编辑合同", edit_pricing: "暂存价格", confirm_pricing: "确认价格", confirm_time: "确认日期", publish_buy_request: "发布买单", edit_seller_preview: "修改资料预览", save_seller_profile: "保存资料"};

const lines = value => value.split(/[\n,，]+/).map(item => item.trim()).filter(Boolean);

function filePicker(root, label, purpose, draftID, onUpload) {
  const wrap = element("label", label);
  const picker = element("input");
  picker.type = "file";
  picker.accept = "image/png,image/jpeg,image/webp" + (purpose === "avatar" ? "" : ",application/pdf");
  const status = element("span");
  picker.addEventListener("change", async () => {
    const file = picker.files[0];
    if (!file) return;
    picker.disabled = true;
    const group = root.closest("details") || root;
    const lock = () => group.querySelectorAll("button").forEach(control => { control.disabled = Boolean(group.querySelector('input[type="file"]:disabled')); });
    lock();
    status.textContent = "正在上传…";
    try {
      const saved = await uploadFile(file, purpose, draftID);
      onUpload(saved.file_id);
      status.textContent = "已选 " + saved.name;
    } catch (error) {
      status.textContent = error.message;
    } finally {
      picker.value = "";
      picker.disabled = false;
      lock();
    }
  });
  wrap.append(picker, status);
  root.append(wrap);
}

export function sellerSaved(data) {
  return [data?.message, data?.reply].some(message => message?.cards?.some(card =>
    card.type === "action_result" && card.data.action === "save_seller_profile" && card.data.result === "saved"));
}

function priceSummary(data) {
  const parts = [];
  function yuan(value) {
    const digits = numberText(value).padStart(3, "0");
    return digits.slice(0, -2) + "." + digits.slice(-2) + " 元";
  }
  if (data.duration_minutes != null) parts.push(numberText(data.duration_minutes) + " 分钟");
  if (data.hourly_rate_cents != null) parts.push(yuan(data.hourly_rate_cents) + "/小时");
  if (data.expected_total_price_cents != null) parts.push("总价 " + yuan(data.expected_total_price_cents));
  return parts.join(" · ");
}

function snapshot(card) {
  const data = card.data;
  const view = element("div");
  view.className = "conversation-card";
  const headings = {buy_request: data.title || "买单草稿", pricing: "价格", time_selection: "候选时间", seller_tags: "公开标签预览", seller_availability: "可交易时间预览", selected_files: "本轮选中的文件", seller_profile: "资料预览", action_result: actionNames[data.action]};
  view.append(element("strong", headings[card.type] || card.type));
  if (card.type === "buy_request") {
    if (data.target_user_id != null) view.append(element("p", "定向用户 #" + numberText(data.target_user_id)));
    for (const [key, label] of Object.entries(draftNames)) {
      if (key !== "title" && data[key] != null && data[key] !== "") view.append(element("p", label + " · " + data[key]));
    }
    const price = priceSummary({...data, ...data.published_terms});
    if (price) view.append(element("p", price));
    if (data.published_terms?.pricing_confirmed) view.append(element("p", "价格已确认"));
    if (data.published_terms?.time_confirmed) view.append(element("p", "候选时间已确认"));
    for (const w of data.time_windows || []) view.append(element("p", timeRange(w)));
  } else if (card.type === "pricing") {
    view.append(element("p", priceSummary(data)));
    view.append(element("p", data.confirmed ? "已确认" : "待确认"));
  } else if (card.type === "time_selection") {
    for (const w of data.time_windows) view.append(element("p", timeRange(w)));
    if (!data.time_windows.length) view.append(element("p", "待选择"));
    if (data.target_seller) {
      view.append(element("p", data.target_seller.nickname + " · 当时可选的空档"));
      for (const w of data.target_seller.available_slots) view.append(element("p", timeRange(w)));
    }
    if (data.issue) view.append(element("p", "候选窗口内缺少足够长的连续空档"));
  } else if (card.type === "seller_tags") {
    view.append(element("p", data.preview.join("、")));
  } else if (card.type === "seller_availability") {
    for (const w of data.preview.availabilities) view.append(element("p", timeRange(w) + (w.repeat === "weekly" ? " · 每周" : "")));
    for (const d of data.preview.date_overrides) view.append(element("p", overrideLabel(d)));
  } else if (card.type === "selected_files") {
    for (const file of data.files) view.append(element("p", file.name + " · " + file.file_id));
  } else if (card.type === "action_result") {
    const details = section("查看本次操作结果");
    details.append(element("pre", data.result === "failed" ? "未完成 · " + data.issue : JSON.stringify(data.after, null, 2)));
    view.append(details);
  } else {
    view.append(element("pre", JSON.stringify(data, null, 2)));
  }
  return view;
}

const pendingForms = new WeakMap();

export function editorForm(version, submit, restored) {
  const groups = new Map();

  function track(key, root, rebuild) {
    const controls = () => Array.from(root.querySelectorAll("input, select, textarea"));
    const read = () => controls().map(node => node.value);
    const initial = read();
    groups.set(key, {initial, read});
    const edit = restored?.get(key);
    if (!edit) return;
    if (rebuild) rebuild(edit.values);
    controls().forEach((node, i) => {
      if (rebuild || edit.values[i] !== edit.initial[i]) node.value = edit.values[i];
    });
  }

  function unstaged(except) {
    const edits = new Map();
    for (const [key, {initial, read}] of groups) {
      if (key === except) continue;
      const values = read();
      if (values.length !== initial.length || values.some((v, i) => v !== initial[i])) edits.set(key, {initial, values});
    }
    return edits;
  }

  function stage(key, action, data) {
    submit(action, data, unstaged(key));
  }

  function confirm(action) {
    if (unstaged().size) return false;
    submit(action, action === "publish_buy_request" ? {expected_version: version} : {});
    return true;
  }

  return {track, stage, confirm};
}

function finalButton(panel, form, label, action) {
  const notice = element("p", "还有尚未暂存的输入，请先暂存修改，核对面板后再提交。");
  notice.setAttribute("role", "status");
  notice.hidden = true;
  panel.append(notice, button(label, () => { notice.hidden = form.confirm(action); }));
}

function buyerPanel(draft, form) {
  const panel = section(draft.status === "published" ? "已发布买单" : "买单合同草稿", true);
  if (draft.status === "published") {
    panel.append(snapshot({type: "buy_request", data: draft}));
    return panel;
  }
  const step = draft.guidance?.step;
  const steps = {subject: "要做的事", price: "时长和出价", time: "候选时间", place: "见面地点", private: "只给经纪人的话", contract: "核对并发出委托"};
  if (steps[step]) panel.append(element("p", "当前正在聊 · " + steps[step]));
  const ceiling = draft.guidance?.price_ceiling;
  const contract = section("合同字段", !step || step === "contract" || step === "place");
  const edits = {};
  for (const [key, label] of Object.entries(draftNames)) {
    if (key === "meeting_mode") {
      const wrap = element("label", label);
      edits[key] = element("select");
      for (const [value, text] of [["", "待定"], ["online", "线上"], ["offline", "线下"]]) edits[key].append(new Option(text, value));
      edits[key].value = draft[key] || "";
      wrap.append(edits[key]);
      contract.append(wrap);
    } else {
      edits[key] = input(contract, label, draft[key], key);
    }
  }
  const caps = {};
  for (const [key, label] of [["hourly_rate_cents", "私密时价上限（分/小时）"], ["total_price_cents", "私密总价上限（分）"]]) {
    caps[key] = input(contract, label, numberText(ceiling?.[key]), "cap_" + key);
  }
  contract.append(button("暂存合同修改", () => {
    const patch = {};
    for (const [key, node] of Object.entries(edits)) if (node.value !== (draft[key] || "")) patch[key] = node.value;
    for (const [key, node] of Object.entries(caps)) {
      const value = node.value.trim();
      if (value === numberText(ceiling?.[key])) continue;
      if (value && !/^[1-9][0-9]*$/.test(value)) {
        node.setCustomValidity("请填写正整数分，或留空撤销上限。"); node.reportValidity(); node.setCustomValidity(""); return;
      }
      (patch.price_ceiling ??= {})[key] = value ? parseLLMJSON(value) : 0;
    }
    form.stage("contract", "edit_draft", patch);
  }));
  form.track("contract", contract);
  panel.append(contract);

  const attachments = section("合同附件");
  const ids = input(attachments, "文件 ID（每行一个）", (draft.attachments || []).map(file => file.file_id).join("\n"), "attachment_file_ids", "textarea");
  form.track("attachments", ids.parentElement);
  filePicker(attachments, "上传合同附件", "trade", numberText(draft.id), id => { ids.value = [...lines(ids.value), id].join("\n"); });
  attachments.append(button("暂存附件", () => form.stage("attachments", "edit_draft", {attachment_file_ids: lines(ids.value)})));
  panel.append(attachments);
  const seller = draft.time_selection.target_seller;
  const target = section(seller ? "定向卖家 · " + seller.nickname : "开放求购 · 选择定向卖家");
  const search = input(target, "@ 已上架卖家的 ID 或昵称");
  const results = element("div");
  target.append(button("搜索卖家", async () => {
    results.replaceChildren();
    try {
      const response = await fetch("/api/users/search?" + new URLSearchParams({query: search.value}));
      const data = parseLLMJSON(await response.text());
      if (!response.ok) throw new Error(data.message);
      if (!data.items.length) results.append(element("p", "没有匹配的卖家"));
      for (const user of data.items) {
        const select = button("选择 " + user.nickname + " @" + user.handle, () => form.stage("target", "edit_draft", {target_user_id: user.user_id}));
        select.disabled = user.user_id === draft.buyer_id;
        results.append(select);
      }
    } catch (error) {
      results.append(element("p", error.message));
    }
  }), results);
  if (seller) target.append(button("改为开放求购", () => form.stage("target", "edit_draft", {target_user_id: null})));
  panel.append(target);

  const current = draft.pricing;
  const price = section("价格 · " + (current.confirmed ? "已确认" : "待确认"), !step || step === "price");
  price.dataset.field = "pricing";
  if (priceSummary(current)) price.append(element("p", priceSummary(current)));
  const inputs = {...current, expected_total_price_cents: current.entered_total_price_cents ?? current.expected_total_price_cents};
  const numbers = {};
  for (const [key, label] of Object.entries(priceNames)) numbers[key] = input(price, label, numberText(inputs[key]), key);
  const rateSource = {seller: "卖家公开报价", buyer: "买家指定", calculated: "系统推算", suggested: "平台需求估价"};
  if (current.rate_source) price.append(element("p", "时价来源 · " + rateSource[current.rate_source]));
  if (current.issue) price.append(element("p", current.issue === "not_exact" ? "当前输入无法换算为有效报价，请调整金额或时长。" : "可补充" + (current.need_one_of || []).map(name => priceNames[name]).join("或") + "。"));
  const basis = element("select");
  basis.append(new Option("沿用当前计算依据", ""));
  for (const [a, b] of [["hourly_rate_cents","duration_minutes"],["duration_minutes","expected_total_price_cents"],["hourly_rate_cents","expected_total_price_cents"]]) {
    basis.append(new Option(priceNames[a] + " + " + priceNames[b], a + "," + b));
  }
  const basisLabel = element("label", "计算依据");
  basisLabel.append(basis);
  price.append(basisLabel);
  function changePrice(action) {
    const data = {};
    for (const [key, node] of Object.entries(numbers)) {
      const value = node.value.trim();
      if (value !== numberText(inputs[key])) {
        if (value && !/^[1-9][0-9]*$/.test(value)) {
          node.setCustomValidity("请填写正整数"); node.reportValidity(); node.setCustomValidity(""); return;
        }
        data[key] = value ? parseLLMJSON(value) : null;
      }
    }
    if (basis.value) data.basis = basis.value.split(",");
    form.stage("price", action, data);
  }
  price.append(button("暂存价格输入", () => changePrice("edit_pricing")), button("确认价格", () => changePrice("confirm_pricing")));
  form.track("price", price);
  panel.append(price);

  const dates = section("候选日期 · " + (draft.time_selection.confirmed ? "已确认" : "待确认"), step === "time");
  dates.dataset.field = "time_windows";
  if (draft.time_selection.issue) dates.append(element("p", "候选窗口内缺少足够长的连续空档，请重新选择。"));
  const rows = element("div");
  function addWindow(w = {}) {
    const row = element("div");
    const from = input(row, "开始（北京时间）", localInput(w.start_at), "", "datetime-local");
    const to = input(row, "结束（北京时间）", localInput(w.end_at), "", "datetime-local");
    from.required = to.required = true;
    row.append(button("移除候选", () => row.remove()));
    rows.append(row);
  }
  for (const w of draft.time_windows) addWindow(w);
  form.track("dates", rows, values => {
    rows.replaceChildren();
    for (let i = 0; i < values.length; i += 2) addWindow();
  });
  if (seller) {
    dates.append(element("p", "卖家未来七天的可用时段（北京时间）"));
    for (const w of seller.available_slots) dates.append(button(timeRange(w), () => addWindow(w)));
    if (!seller.available_slots.length) dates.append(element("p", "暂无空档"));
  }
  dates.append(rows, button("添加候选时段", () => addWindow()));
  function saveDates(action) {
    const windows = [];
    for (const row of rows.children) {
      const [from, to] = row.querySelectorAll("input");
      if (!from.reportValidity() || !to.reportValidity()) return;
      windows.push({start_at: from.value + ":00+08:00", end_at: to.value + ":00+08:00"});
    }
    form.stage("dates", action, {time_windows: windows});
  }
  dates.append(button("暂存候选", () => saveDates("edit_draft")), button("确认日期", () => saveDates("confirm_time")));
  panel.append(dates);
  finalButton(panel, form, "确认发出", "publish_buy_request");
  return panel;
}

function sellerPanel(data, form, submit) {
  const panel = section("我的资料 · " + (data.pending ? "待保存" : "已保存"), true);
  const current = section("当前公开资料");
  current.append(element("p", data.current.tags.join("、")));
  for (const w of data.current.availabilities) current.append(element("p", timeRange(w) + (w.repeat === "weekly" ? " · 每周" : "")));
  for (const d of data.current.date_overrides) current.append(element("p", overrideLabel(d)));
  panel.append(current);
  const details = section("本人资料与上架信息", true);
  const fields = section("编辑资料字段", true);
  const inputs = new Map();
  const values = data.preview;
  for (const [key, label] of Object.entries({nickname:"昵称", city:"城市", gender:"性别（male / female）", avatar_file_id:"头像文件 ID", bio:"简介", expected_hourly_rate_cents:"期望时价（分/小时）", attachment_file_ids:"作品文件 ID（每行一个）", trading_preferences:"私密接单偏好（每行一条）"})) {
    const list = ["attachment_file_ids", "trading_preferences"].includes(key);
    const initial = list ? (values[key] ?? []).join("\n") : key === "expected_hourly_rate_cents" ? numberText(values[key]) : String(values[key] ?? "");
    const control = input(fields, label, initial, key, list ? "textarea" : "text");
    if (key === "expected_hourly_rate_cents") {
      control.inputMode = "numeric";
      control.pattern = "[1-9][0-9]*00";
      control.required = true;
    }
    inputs.set(key, {control, initial, list});
  }
  form.track("profile", fields);
  details.append(fields);
  filePicker(details, "上传头像", "avatar", "", id => { inputs.get("avatar_file_id").control.value = id; });
  filePicker(details, "上传作品", "portfolio", "", id => {
    const control = inputs.get("attachment_file_ids").control;
    control.value = [...lines(control.value), id].join("\n");
  });
  details.append(button("暂存资料修改", () => {
    const changes = {};
    for (const [key, {control, initial, list}] of inputs) {
      if (control.value === initial) continue;
      if (key === "expected_hourly_rate_cents") {
        if (!control.reportValidity()) return;
        changes[key] = parseLLMJSON(control.value);
      } else {
        changes[key] = list ? lines(control.value) : control.value;
      }
    }
    form.stage("profile", "edit_seller_preview", {profile_changes: changes});
  }));
  panel.append(details);
  const tags = input(panel, "预览标签（每行一个）", data.preview.tags.join("\n"), "tag_changes", "textarea");
  form.track("tags", tags.parentElement);
  panel.append(button("暂存标签修改", () => {
    const desired = tags.value.split("\n").map(t => t.trim()).filter(Boolean);
    form.stage("tags", "edit_seller_preview", {tag_changes: {add: desired.filter(t => !data.preview.tags.includes(t)), remove: data.preview.tags.filter(t => !desired.includes(t))}});
  }));
  const slots = section("预览开放时段（北京时间）", true);
  slots.dataset.field = "availability_changes";
  function slotEditor(w) {
    const group = section(w ? timeRange(w) + (w.repeat === "weekly" ? " · 每周" : " · 单次") : "新增开放时段");
    const from = input(group, "开始", localInput(w?.start_at), "", "datetime-local");
    const to = input(group, "结束", localInput(w?.end_at), "", "datetime-local");
    from.required = to.required = true;
    const repeat = element("select");
    repeat.append(new Option("单次", ""), new Option("每周重复", "weekly"));
    repeat.value = w?.repeat || "";
    const label = element("label", "重复方式");
    label.append(repeat);
    group.append(label);
    const key = w ? "slot-" + numberText(w.id) : "new-slot";
    form.track(key, group);
    const current = w && data.current.availabilities.find(record => numberText(record.id) === numberText(w.id));
    const series = w?.repeat === "weekly" || current?.repeat === "weekly";
    function stage(op) {
      const ch = {op};
      if (w) {ch.id = w.id; ch.scope = series ? "series" : "once";}
      if (op !== "remove") {
        if (!from.reportValidity() || !to.reportValidity()) return;
        Object.assign(ch, {start_at: from.value + ":00+08:00", end_at: to.value + ":00+08:00", repeat: repeat.value});
      }
      form.stage(key, "edit_seller_preview", {availability_changes: [ch]});
    }
    group.append(button(w ? (series ? "暂存整组修改" : "暂存时段修改") : "暂存新增时段", () => stage(w ? "update" : "add")));
    if (w) group.append(button(series ? "暂存移除整组" : "暂存移除时段", () => stage("remove")));
    slots.append(group);
  }
  for (const w of data.preview.availabilities) slotEditor(w);
  slotEditor();
  panel.append(slots);
  const dates = section("指定日期的开放状态（北京时间）", true);
  dates.dataset.field = "date_overrides";
  for (const d of data.preview.date_overrides) dates.append(element("p", overrideLabel(d)));
  const from = input(dates, "开始", "", "", "datetime-local");
  const to = input(dates, "结束", "", "", "datetime-local");
  from.required = to.required = true;
  const state = element("select");
  for (const [value, text] of Object.entries(dateStates)) state.append(new Option(text, value));
  const label = element("label", "指定区间");
  label.append(state);
  dates.append(label);
  form.track("date-override", dates);
  dates.append(button("暂存日期设置", () => {
    if (!from.reportValidity() || !to.reportValidity()) return;
    form.stage("date-override", "edit_seller_preview", {date_overrides: [{start_at: from.value + ":00+08:00", end_at: to.value + ":00+08:00", state: state.value}]});
  }));
  panel.append(dates);
  if (data.pending) {
    finalButton(panel, form, "保存我的资料", "save_seller_profile");
    panel.append(button("撤销全部待保存修改", () => submit("edit_seller_preview", {replace: true})));
  }
  return panel;
}

export function showConversation(root, method, pattern, data, field, navigate, sellerSession = false) {
  const detailRoute = "GET /api/conversations/:conversationId";
  const brokerScene = scene => scene === "buy_request" || scene === "time_listing";
  function deleteButton(id) {
    const label = sellerSession ? "退出本次编辑" : "删除会话";
    const remove = button(label, () => {
      field("conversationId").value = id;
      navigate("DELETE /api/conversations/:conversationId", true);
    });
    remove.setAttribute("aria-label", label + " #" + id);
    return remove;
  }
  const saved = sellerSaved(data);
  if (saved || method === "DELETE" && sellerSession) {
    field("conversationId").value = "";
    pendingForms.delete(root);
    root.append(element("p", saved ? (data.reply?.text || "挂牌资料已保存，本次编辑已结束。") : "已退出，本次草稿已丢弃。"), button("开始新的挂牌编辑", () => {
      field("scene").value = "time_listing";
      navigate("POST /api/conversations", true);
    }));
    return;
  }
  if (method === "DELETE") {
    field("conversationId").value = "";
    root.append(element("p", "会话已删除。"), button("查看会话列表", () => navigate("GET /api/conversations", true)));
    return;
  }
  if (pattern === "/api/conversations" && data.items) {
    for (const item of data.items) {
      const row = element("article");
      const label = ["#" + numberText(item.id) + " " + item.title];
      if (item.booking_id) label.push("交易 #" + numberText(item.booking_id));
      if (item.unread_count) label.push(numberText(item.unread_count) + " 条未读");
      if (item.read_only) label.push("只读");
      if (item.last_message_preview !== item.title) label.push(item.last_message_preview || "尚无消息");
      const open = button(label.join(" · "), () => {
        field("conversationId").value = numberText(item.id);
        navigate(detailRoute, true);
      });
      prependTargetAvatar(open, item.target_avatar);
      row.append(open);
      if (brokerScene(item.scene)) row.append(deleteButton(numberText(item.id)));
      root.append(row);
    }
    if (!data.items.length) root.append(element("p", "暂无会话。"));
    return;
  }
  if (data.conversation) {
    field("conversationId").value = numberText(data.conversation.id);
    const title = element("h3", data.conversation.title);
    prependTargetAvatar(title, data.conversation.target_avatar);
    root.append(title);
  }
  const id = field("conversationId").value;
  if (!id) return;
  let lastAttempt;
  const pending = pendingForms.get(root);
  pendingForms.delete(root);
  const restored = pending?.key === data.message?.client_action_id ? pending?.edits : undefined;
  function submit(action, payload, edits) {
    const body = JSON.stringify(payload);
    if (lastAttempt?.action !== action || lastAttempt.body !== body) lastAttempt = {action, body, key: clientID()};
    pendingForms.set(root, {key: lastAttempt.key, edits});
    field("conversationId").value = id;
    field("action_type").value = action;
    field("action_data").value = body;
    field("client_action_id").value = lastAttempt.key;
    navigate("POST /api/conversations/:conversationId/actions", true);
  }
  const buyCard = data.pinned_cards?.find(card => card.type === "buy_request");
  const readOnly = data.conversation?.read_only ?? (data.pinned_cards?.length ? buyCard?.data.status === "published" : undefined);
  if (readOnly) root.append(element("p", "已发布买单的会话只能查看历史。"));
  if (readOnly === false) {
    const compose = section("继续聊天", true);
    const message = input(compose, "发给经纪人", "", "message", "textarea");
    const selected = [];
    const pick = id => { selected.push(id); };
    if (buyCard) filePicker(compose, "随消息选择合同附件", "trade", numberText(buyCard.data.id), pick);
    if (sellerSession) {
      filePicker(compose, "随消息选择作品", "portfolio", "", pick);
      filePicker(compose, "随消息选择头像", "avatar", "", pick);
    }
    compose.append(button("发送消息", () => {
      if (!message.value.trim()) { message.focus(); return; }
      field("conversationId").value = id;
      field("client_message_id").value = "";
      field("text").value = message.value;
      field("file_ids").value = selected.join("\n");
      navigate("POST /api/conversations/:conversationId/messages", true);
    }));
    root.append(compose);
  }
  root.append(button(sellerSession ? "查看本轮草稿" : "重新打开会话面板", () => {field("conversationId").value = id; navigate(detailRoute, true);}));
  const brokerChat = data.conversation
    ? brokerScene(data.conversation.scene)
    : data.pinned_cards?.some(card => ["buy_request", "seller_profile"].includes(card.type));
  if (sellerSession || data.conversation && brokerChat) root.append(deleteButton(id));
  for (const card of data.pinned_cards || []) {
    const form = editorForm(card.version, submit, restored);
    if (card.type === "buy_request") root.append(buyerPanel(card.data, form));
    else if (card.type === "seller_profile") root.append(sellerPanel(card.data, form, submit));
    else root.append(snapshot(card));
  }
  const messages = data.messages?.items ?? data.items ?? [data.message, data.reply].filter(Boolean);
  if (messages.length) root.append(element("h3", sellerSession ? "本轮消息" : "会话历史"));
  for (const message of messages) {
    const item = element("article");
    const own = numberText(message.sender_participant_id) === numberText(data.self_participant_id) || message === data.message;
    item.append(element("strong", "#" + numberText(message.id) + " · " + (own ? "我" : message.reply_to_id ? "经纪人" : "参与者 #" + numberText(message.sender_participant_id))));
    if (message.text) item.append(element("p", message.text));
    for (const card of message.cards) item.append(snapshot(card));
    if (!readOnly && own && message.client_message_id && brokerChat && message === messages.at(-1)) {
      item.append(button("重试这条消息的回复", () => {
        field("conversationId").value = id;
        field("messageId").value = numberText(message.id);
        navigate("POST /api/conversations/:conversationId/messages/:messageId/retry", true);
      }));
    }
    root.append(item);
  }
  if (brokerChat && data.message && data.reply === null) root.append(element("p", data.feedback || "消息已保存，暂无回复。"));
}
