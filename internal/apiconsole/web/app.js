import {setupHomePanel} from "./home.js";
import {displayFile, fileRequest, setupFilePanel, uploadFile} from "./files.js";
import {createLLMForm, parseLLMJSON as parseExactJSON} from "./llm.js";
import {openTradeRoom} from "./trade-room.js";
import {clientID, sellerSaved, showConversation} from "./conversation.js";

import {canApplySuggestion, draftContext, rebaseTerms, showBooking, showTranscript} from "./booking.js";

const form = document.getElementById("request-form");
const controls = document.getElementById("controls");
const fields = document.getElementById("fields");
const operation = document.getElementById("operation");
const sendRequest = document.getElementById("send-request");
const registrationBack = document.getElementById("registration-back");
const registrationCancel = document.getElementById("registration-cancel");
const next = document.getElementById("next");
const identity = document.getElementById("identity");
const lastRequest = document.getElementById("last-request");
const requestDetail = document.getElementById("request-detail");
const requestBody = document.getElementById("request-body");
const responseBody = document.getElementById("response-body");
const listingValuation = document.getElementById("listing-valuation");
const discoverySummary = document.getElementById("discovery-summary");
const tradeSummary = document.getElementById("trade-summary");
const editAvailabilities = document.getElementById("edit-availabilities");
const boundBookings = document.getElementById("bound-bookings");
const buyRequestLinks = document.getElementById("buy-request-links");
const statusOutput = document.getElementById("status");
const registrationPath = "/api/auth/register";
const listingPath = "/api/listing";
const jsonRequestFields = new Set(["draft_create", "draft_patch", "listing_create", "listing_patch", "home_generate", "home_intake", "home_value"]);
const registrationAccountFields = new Set(["register_email", "register_handle", "register_password"]);
let registrationStep = "";
setupFilePanel();
let sellerSessionID = "";
let savingSeller = false;
let leftSellerPage = false;
const llmPath = "/api-console/llm/complete";
const llmForm = location.protocol === "file:" ? null : createLLMForm();

function resetPreview(requestLabel, status, keepPanel) {
  stopMatchingWatch();
  document.getElementById("business-files").replaceChildren();
  lastRequest.textContent = requestLabel;
  statusOutput.textContent = status;
  statusOutput.dataset.state = "pending";
  requestDetail.hidden = true;
  requestBody.textContent = "";
  responseBody.textContent = "";
  responseBody.hidden = true;
  discoverySummary.hidden = true;
  listingValuation.hidden = true;
  tradeSummary.hidden = true;
  if (!tradeRoom) document.getElementById("booking-detail").replaceChildren();
  editAvailabilities.replaceChildren();
  boundBookings.replaceChildren();
  if (!tradeRoom) buyRequestLinks.replaceChildren();
  if (!keepPanel) document.getElementById("conversation-result").replaceChildren();
}

function field(name) {
  return form.elements.namedItem(name);
}

const negotiationStatus = document.getElementById("a2a-status");
let matchingWatch;
function stopMatchingWatch() {
  matchingWatch?.abort();
  matchingWatch = undefined;
  negotiationStatus.replaceChildren();
}

function followMatching(id, initial) {
  stopMatchingWatch();
  const watch = new AbortController();
  matchingWatch = watch;
  const line = document.createElement("p");
  line.textContent = "正在读取匹配进展。";
  negotiationStatus.append(line);
  let timer;
  let revision;
  watch.signal.addEventListener("abort", () => clearTimeout(timer), {once: true});
  async function refresh(detail) {
    try {
      if (!detail) {
        const response = await fetch("/api/trade-management/buy-requests/" + id, {credentials: "same-origin", signal: watch.signal});
        const body = parseExactJSON(await response.text());
        if (!response.ok) throw new Error(body.message);
        detail = body;
      }
      if (watch.signal.aborted) return;
      if (detail.matching.open) timer = setTimeout(refresh, 2000);
      const nextRevision = JSON.stringify([detail.buy_request.revision, detail.matching.slots_limit, detail.actions]);
      if (revision === nextRevision) return;
      revision = nextRevision;
      negotiationStatus.replaceChildren(line);
      if (detail.buy_request.group === "ended") {
        const result = {cancelled: "已取消", no_deal: "未成交", booked: "已成交"}[detail.buy_request.status];
        line.textContent = ["委托已结束（" + result + "）。", detail.outcome?.blocker, detail.outcome?.suggestion].filter(Boolean).join(" ");
      } else if (detail.buy_request.kind === "open" && detail.matching.open) {
        const {slots_used, slots_limit} = detail.matching;
        line.textContent = "开放委托匹配中，已占用 " + slots_used + "/" + slots_limit + " 个合同名额。";
      } else if (detail.buy_request.kind === "open" && detail.bookings.length) {
        line.textContent = "匹配已结束，仍有 " + detail.matching.slots_used + " 笔有效交易。";
      } else if (detail.bookings.length) {
        line.textContent = "两位经纪人已谈成第 1 版合同。";
      } else if (detail.matching.open) {
        line.textContent = "两位经纪人正在协商。";
      } else {
        line.textContent = [detail.outcome?.blocker ?? "本次匹配已结束。", detail.outcome?.suggestion].filter(Boolean).join(" ");
      }
      for (const b of detail.bookings) actionButton(negotiationStatus, "查看合同 · " + b.title, () => roomNavigate("booking", JSON.stringify(b.id)));
      if (detail.actions.can_stop_matching) actionButton(negotiationStatus, "只停止匹配", () => prepareMatching(detail, "stop"));
      if (detail.actions.primary) actionButton(negotiationStatus, "取消委托和选中的交易", () => prepareMatching(detail, "cancel"));
      if (detail.actions.primary === "end_request") actionButton(negotiationStatus, "付款后调整匹配与其他谈判", () => prepareMatching(detail, "adjust"));
      if (detail.actions.can_reissue) actionButton(negotiationStatus, "改条件再发一份", () => {
        chooseRoute("POST /api/buy-requests/:id/reissue");
        field("id").value = id;
        field("client_request_id").value = clientID();
        form.requestSubmit();
      });
    } catch (error) {
      if (!watch.signal.aborted) {
        line.textContent = "读取协商进展失败。" + error.message;
        actionButton(negotiationStatus, "重新读取", () => followMatching(id));
      }
    }
  }
  void refresh(initial);
}

let latestContract = null;
let tradeRoom;
const sentDrafts = new Map();

function currentDraft(room) {
  if (latestContract?.room !== room || latestContract.status !== "negotiating") return null;
  return draftContext(parseExactJSON(field("terms").defaultValue), parseExactJSON(field("terms").value), Number(field("base_version_no").value));
}

function showSuggestion(article, room, inputKey, patch, refreshBooking) {
  const section = document.createElement("section");
  const title = document.createElement("strong");
  title.textContent = "私有草稿建议 · 基于第 " + patch.base_version_no + " 版";
  const comparison = document.createElement("pre");
  comparison.textContent = JSON.stringify(patch.changes, null, 2);
  const status = document.createElement("p");
  section.append(title, comparison, status);
  article.append(section);
  const apply = actionButton(section, "核对并带入我的草稿", async () => {
    try {
      const booking = await refreshBooking();
      if (!booking) return;
      const current = currentDraft(room);
      const sent = sentDrafts.get(room + "/" + inputKey());
      if (!canApplySuggestion(patch, sent, current, booking.contract.current_version_no)) {
        status.textContent = booking.status === "negotiating"
          ? "请逐项核对。原提问时的草稿与当前草稿未能匹配。"
          : "合同已定稿，建议仅供回看。";
        const mine = parseExactJSON(field("terms").value);
        comparison.textContent = JSON.stringify(Object.fromEntries(Object.entries(patch.changes).map(([key, proposed]) =>
          [key, {"我的草稿": mine[key], "建议": proposed}])), null, 2);
        if (booking.status === "negotiating") openDraftEditor();
        return;
      }
      field("terms").value = JSON.stringify({...parseExactJSON(field("terms").value), ...patch.changes}, null, 2);
      status.textContent = "已带入你的草稿。点击「发出新版」后对方可见。";
      openDraftEditor();
    } catch (error) {
      if (error.name !== "AbortError") status.textContent = error.message;
    }
  });
  apply.dataset.draftSuggestion = "";
}

function openDraftEditor() {
  chooseRoute("POST /api/bookings/:bookingId/contract-versions");
  field("terms").focus();
}

function clearRoomInput() {
  for (const name of ["text", "file_ids", "client_message_id", "draft_context", "last_read_message_id"]) field(name).value = "";
}

function closeTradeRoom() {
  if (tradeRoom) clearRoomInput();
  tradeRoom?.close();
  tradeRoom = null;
}

function roomNavigate(action, id, message) {
  if (action === "booking" || action === "transcript") {
    field("bookingId").value = id;
    chooseRoute(action === "transcript" ? "GET /api/bookings/:bookingId/a2a-transcript" : "GET /api/bookings/:bookingId");
    form.requestSubmit();
    return;
  }
  field("conversationId").value = id;
  if (action === "send") {
    field("client_message_id").value = field("text").value = field("file_ids").value = "";
    field("draft_context").value = "";
    try {
      const draft = currentDraft(id);
      if (draft && draft.base_version_no === latestContract.version) field("draft_context").value = JSON.stringify(draft, null, 2);
    } catch (error) {
      statusOutput.textContent = "当前草稿无法随问题发送。" + error.message;
    }
    chooseRoute("POST /api/conversations/:conversationId/messages");
    field("text").focus();
  } else if (action === "retry") {
    field("messageId").value = message;
    chooseRoute("POST /api/conversations/:conversationId/messages/:messageId/retry");
    form.requestSubmit();
  } else {
    chooseRoute("GET /api/conversations/:conversationId");
    form.requestSubmit();
  }
}

function refreshDraftReview() {
  const section = document.getElementById("draft-review");
  const draft = field("terms");
  const active = latestContract && latestContract.id === field("bookingId").value;
  const editing = selectedRequest().names.includes("terms") && active && draft.value !== latestContract.text;
  section.hidden = !editing;
  if (!editing) return;
  const stale = Number(field("base_version_no").value) !== latestContract.version;
  document.getElementById("draft-state").textContent = stale
    ? "对方已更新到第 " + latestContract.version + " 版。你的改动仍在，请核对最新条款。"
    : "合同有未发出的改动。";
  document.getElementById("draft-rebase").hidden = !stale;
}

document.getElementById("draft-restore").onclick = () => {
  field("terms").value = field("terms").defaultValue = latestContract.text;
  field("base_version_no").value = latestContract.version;
  refreshDraftReview();
};
document.getElementById("draft-rebase").onclick = () => {
  const draft = field("terms");
  try {
    const terms = rebaseTerms(parseExactJSON(draft.defaultValue), parseExactJSON(draft.value), parseExactJSON(latestContract.text));
    draft.defaultValue = latestContract.text;
    draft.value = JSON.stringify(terms, null, 2);
  } catch (error) {
    document.getElementById("draft-state").textContent = "请先修正条款，再套用最新版。" + error.message;
    return;
  }
  field("base_version_no").value = latestContract.version;
  refreshDraftReview();
};

function clearBookingEditor() {
  latestContract = null;
  const draft = field("terms");
  draft.value = draft.defaultValue = "";
  delete draft.dataset.owner;
  field("allocation").value = field("allocation").defaultValue;
  for (const name of ["bookingId", "expected_revision", "base_version_no", "versionNo", "roundNo", "client_request_id", "reason", "matching_revision"]) field(name).value = "";
  refreshDraftReview();
}

function clearSellerForm() {
  for (const name of ["conversationId", "messageId", "text", "file_ids", "client_message_id", "client_action_id"]) field(name).value = "";
  field("action_data").value = "{}";
}

function leaveSellerSession() {
  if (!sellerSessionID) return;
  const id = sellerSessionID;
  sellerSessionID = "";
  if (field("conversationId").value === id) clearSellerForm();
  if (!savingSeller) {
    return fetch("/api/conversations/" + id, {method: "DELETE", credentials: "same-origin", keepalive: true})
      .catch(error => console.error("退出挂牌编辑失败", error));
  }
}

function beijingDateTime(date) {
  return new Date(date.getTime() + 8 * 3600000).toISOString().slice(0, 16);
}

function defaultTime(daysAhead, hour) {
  const day = beijingDateTime(new Date(Date.now() + daysAhead * 86400000)).slice(0, 10);
  return day + "T" + String(hour).padStart(2, "0") + ":00";
}

field("from").value = defaultTime(0, 0);
field("to").value = defaultTime(7, 0);
field("start_at").value = defaultTime(2, 10);
field("end_at").value = defaultTime(2, 11);
field("draft_create").value = JSON.stringify({
  title: "一起练习街头摄影",
  details: "想练习人像构图",
  target_user_id: null,
  counterparty_requirements: "有街头摄影经验",
  duration_minutes: 60,
  expected_total_price_cents: 49999,
  time_windows: [{start_at: defaultTime(2, 10) + ":00+08:00", end_at: defaultTime(2, 13) + ":00+08:00"}],
  meeting_mode: "offline",
  location: "西湖附近",
  attachment_file_ids: [],
  private_notes: ""
}, null, 2);

function resetListingForms() {
  document.getElementById("listing-source").textContent = "";
  document.getElementById("listing-source").hidden = true;
  field("listing_create").value = JSON.stringify({
    tags: ["摄影"],
    expected_hourly_rate_cents: 20000,
    availabilities: [{
      start_at: defaultTime(2, 10) + ":00+08:00",
      end_at: defaultTime(2, 12) + ":00+08:00"
    }]
  }, null, 2);
  field("listing_patch").value = "";
}

resetListingForms();

function selectedRequest() {
  const { route, fields } = operation.selectedOptions[0].dataset;
  const [method, path] = route.split(" ");
  return { method, path, names: fields ? fields.split(" ") : [] };
}

function setNextCursor(cursor) {
  next.value = cursor || "";
  next.disabled = !next.value;
}

function resetRegistration(step) {
  for (const input of fields.querySelectorAll('[name^="register_"]')) input.value = "";
  registrationStep = step;
}

function selectOperation() {
  stopMatchingWatch();
  document.getElementById("request-cancellations").hidden = true;
  field("cancel_booking_ids").readOnly = false;
  const { method, path, names } = selectedRequest();
  const editingRoomBooking = path === "/api/bookings/:bookingId/contract-versions" && latestContract?.room === tradeRoom?.id && latestContract?.id === field("bookingId").value;
  if (tradeRoom && !editingRoomBooking && (!path.startsWith("/api/conversations/:conversationId") || tradeRoom.id !== field("conversationId").value)) closeTradeRoom();
  llmForm?.setActive(path === llmPath);
  const registering = path === registrationPath;
  if (registering && !registrationStep) {
    resetRegistration("account");
  } else if (!registering && registrationStep) {
    resetRegistration("");
  }
  const collectingAccount = registrationStep === "account";
  const activeFields = registering
    ? names.filter(name => registrationAccountFields.has(name) === collectingAccount)
    : names;
  const visible = new Set(activeFields);
  for (const match of path.matchAll(/:(\w+)/g)) visible.add(match[1]);
  fields.hidden = visible.size === 0;
  const source = document.getElementById("listing-source");
  source.hidden = !visible.has("listing_create") || !source.textContent;
  for (const input of fields.querySelectorAll("input, select, textarea")) {
    input.disabled = !visible.has(input.name);
    input.closest("label").hidden = input.disabled;
  }
  document.getElementById("route").textContent = method + " " + path;
  sendRequest.textContent = registering ? (collectingAccount ? "下一步" : "完成注册") : path === "/api/bookings/:bookingId/contract-versions" ? "发出新版" : "发送请求";
  registrationBack.hidden = !registering || collectingAccount;
  registrationCancel.hidden = !registering;
  field("cursor").value = "";
  next.hidden = !visible.has("cursor");
  refreshDraftReview();
  setNextCursor("");
}

operation.addEventListener("change", selectOperation);
function chooseRoute(route) {
  operation.selectedIndex = operation.querySelector('option[data-route="' + route + '"]').index;
  selectOperation();
}

function actionButton(container, text, click) {
  const button = document.createElement("button");
  button.type = "button";
  button.textContent = text;
  button.onclick = click;
  container.append(button);
  return button;
}

function prepareMatching(detail, action) {
  const cancel = action === "cancel";
  chooseRoute(cancel ? "POST /api/buy-requests/:id/cancel" : "PATCH /api/buy-requests/:id/matching");
  field("id").value = JSON.stringify(detail.buy_request.id);
  field("matching_revision").value = JSON.stringify(detail.buy_request.revision);
  field("stop_matching").value = String(action === "stop");
  const ids = field("cancel_booking_ids");
  ids.value = "[]";
  if (action === "stop") return;
  const choices = document.getElementById("request-cancellations");
  const legend = document.createElement("legend");
  legend.textContent = cancel ? "随委托一起取消的交易" : "选择要取消的其他谈判";
  choices.replaceChildren(legend);
  const eligible = new Set(detail.actions.cancelable_booking_ids.map(id => JSON.stringify(id)));
  for (const b of detail.bookings) {
    if (b.status === "cancelled" || (!cancel && b.group !== "negotiating")) continue;
    const label = document.createElement("label");
    const box = document.createElement("input");
    box.type = "checkbox";
    box.value = JSON.stringify(b.id);
    box.checked = cancel && eligible.has(box.value);
    box.disabled = !eligible.has(box.value) || detail.buy_request.kind === "directed";
    label.append(box, " " + b.title + (eligible.has(box.value) ? "" : "（当前不可取消）"));
    choices.append(label);
  }
  const sync = () => { ids.value = "[" + Array.from(choices.querySelectorAll(":checked"), box => box.value).join(",") + "]"; };
  choices.onchange = sync;
  sync();
  choices.hidden = choices.childElementCount === 1;
  ids.readOnly = !choices.hidden;
}

registrationBack.addEventListener("click", () => {
  registrationStep = "account";
  selectOperation();
  field("register_email").focus();
});
registrationCancel.addEventListener("click", () => {
  operation.selectedIndex = 0;
  selectOperation();
  operation.focus();
});
window.addEventListener("pagehide", () => {
  closeTradeRoom();
  if (sellerSessionID) {
    leftSellerPage = true;
    leaveSellerSession();
    resetPreview("", "", false);
  }
  if (registrationStep) {
    resetRegistration("account");
    selectOperation();
  }
});
window.addEventListener("pageshow", event => {
  if (event.persisted && leftSellerPage) location.reload();
});
form.addEventListener("input", ({ target }) => {
  if (target.name === "conversationId" && tradeRoom && tradeRoom.id !== target.value) closeTradeRoom();
  if (target.name === "bookingId") {
    field("expected_revision").value = "";
    field("client_request_id").value = "";
  }
  if (["terms", "base_version_no", "bookingId"].includes(target.name)) refreshDraftReview();
  if (["action_type", "action_data", "conversationId"].includes(target.name)) field("client_action_id").value = "";
  if (["text", "draft_context", "file_ids"].includes(target.name)) field("client_message_id").value = "";
  const { names } = selectedRequest();
  if (names.includes("cursor") && names.includes(target.name)) {
    if (target.name !== "cursor") field("cursor").value = "";
    setNextCursor("");
  }
});
selectOperation();
if (location.protocol !== "file:") {
  controls.disabled = false;
  identity.textContent = "当前账号待查询";
}

const examples = document.getElementById("examples");
const conversationExamples = document.getElementById("conversation-examples");
async function refreshConversationExamples() {
  const response = await fetch("/api-console");
  if (!response.ok) return;
  const page = new DOMParser().parseFromString(await response.text(), "text/html");
  conversationExamples.replaceChildren(...page.getElementById("conversation-examples").children);
}

examples.hidden = location.protocol === "file:" || !examples.querySelector("[data-example-email]");
examples.addEventListener("click", event => {
  const button = event.target.closest("button");
  if (!button) return;
  if (button.dataset.homePath) {
    chooseRoute("POST " + button.dataset.homePath);
    field(selectedRequest().names[0]).value = JSON.stringify(parseExactJSON(button.dataset.homeBody), null, 2);
    return;
  }
  let route;
  if (button.dataset.exampleEmail) {
    route = "POST /api/auth/login";
    field("email").value = button.dataset.exampleEmail;
    field("password").value = document.getElementById("example-password").textContent;
  } else if (button.hasAttribute("data-new-seller")) {
    route = "POST /api/conversations";
    field("scene").value = "time_listing";
  } else if (button.dataset.exampleRequest) {
    route = "GET /api/trade-management/buy-requests/:id";
    field("id").value = button.dataset.exampleRequest;
  } else if (button.dataset.exampleConversation) {
    route = "GET /api/conversations/:conversationId";
    field("conversationId").value = button.dataset.exampleConversation;
  } else {
    route = "GET /api/bookings/:bookingId";
    field("bookingId").value = button.dataset.exampleBooking;
    field("expected_revision").value = "";
  }
  operation.selectedIndex = operation.querySelector('option[data-route="' + route + '"]').index;
  selectOperation();
  form.requestSubmit();
});

function readValue(name) {
  if (name === "file_ids") return field(name).value.trim() ? field(name).value.trim().split(/[\s,，]+/) : undefined;
  if (name === "draft_context") return field(name).value.trim() ? parseExactJSON(field(name).value) : undefined;
  if (name === "stop_matching") return field(name).value === "true";
  if (["terms", "allocation", "cancel_booking_ids"].includes(name)) return parseExactJSON(field(name).value);
  const input = field(name);
  if (name === "repeat" && input.value === "") return undefined;
  if (["expected_revision", "matching_revision", "last_read_message_id"].includes(name) && /^\d+$/.test(input.value)) return parseExactJSON(input.value.replace(/^0+(?=\d)/, ""));
  if (input.type === "number") return input.value === "" ? undefined : input.valueAsNumber;
  if (input.type === "datetime-local" && input.value) return new Date(input.value + "+08:00").toISOString();
  return input.value;
}

function buildRequest(method, pattern, names) {
  let path = pattern.replace(/:(\w+)/g, (_, name) => encodeURIComponent(field(name).value));
  if (jsonRequestFields.has(names[0])) {
    const json = field(names[0]).value.trim() || "{}";
    if (!json.startsWith("{")) throw new Error("请求字段须为 JSON 对象");
    return {path, body: parseExactJSON(json)};
  }
  if (names.includes("action_type")) {
    const key = field("client_action_id");
    if (!key.value) key.value = clientID();
    return {path, body: {client_action_id: key.value, action: field("action_type").value, data: parseExactJSON(field("action_data").value)}};
  }
  const query = new URLSearchParams();
  const body = {};
  if (names.includes("client_request_id") && !field("client_request_id").value) field("client_request_id").value = clientID();
  if (names.includes("client_message_id") && !field("client_message_id").value) {
    field("client_message_id").value = clientID();
  }
  for (const name of names) {
    if (field(name).type === "file" || (name === "avatar_file_id" && !field(name).value)) continue;
    if (method === "GET") {
      const value = field(name).type === "datetime-local" ? readValue(name) : field(name).value;
      const queryName = {booking_group: "group", request_group: "group", booking_sort: "sort", request_sort: "sort", request_status: "status", scene_filter: "scene", filter_city: "city", filter_gender: "gender"}[name] ?? name;
      if (value !== "") query.set(queryName, value);
    } else {
      const value = readValue(name);
      if (value !== undefined) body[pattern === registrationPath ? name.slice("register_".length) : name === "matching_revision" ? "expected_revision" : name] = value;
    }
  }
  if (query.size) path += "?" + query.toString();
  return { path, body: method !== "GET" && names.length ? body : undefined };
}

function fillAvailability(record) {
  const first = record.first_slot ?? record;
  field("availabilityId").value = record.id;
  field("repeat").value = record.repeat ?? "";
  field("start_at").value = beijingDateTime(new Date(first.start_at));
  field("end_at").value = beijingDateTime(new Date(first.end_at));
}

function showAvailabilityEdits(calendar) {
  function editDate(slot, state, label) {
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = label + " · " + beijingDateTime(new Date(slot.start_at)).replace("T", " ");
    button.addEventListener("click", () => {
      operation.selectedIndex = operation.querySelector('[data-route="PUT /api/calendar/date-overrides"]').index;
      selectOperation();
      field("start_at").value = beijingDateTime(new Date(slot.start_at));
      field("end_at").value = beijingDateTime(new Date(slot.end_at));
      field("state").value = state;
      field("start_at").focus();
    });
    editAvailabilities.append(button);
  }
  const shown = new Set();
  for (const record of calendar.availabilities) {
    if (record.repeat === "weekly") editDate(record, "unavailable", "仅调整这一次");
    if (shown.has(record.id)) continue;
    shown.add(record.id);
    const button = document.createElement("button");
    button.type = "button";
    const date = beijingDateTime(new Date(record.start_at)).replace("T", " ");
    button.textContent = (record.repeat === "weekly" ? "编辑整组" : "编辑单次") + " · " + date + " · #" + record.id;
    button.addEventListener("click", () => {
      operation.selectedIndex = operation.querySelector('[data-route="PUT /api/calendar/availabilities/:availabilityId"]').index;
      selectOperation();
      fillAvailability(record);
      field("start_at").focus();
    });
    editAvailabilities.append(button);
  }
  for (const d of calendar.date_overrides) editDate(d, "inherit", d.state === "available" ? "调整当次开放" : "调整当次关闭");
}

function bookingLink(card) {
  const id = JSON.stringify(card.id);
  actionButton(boundBookings, "#" + id + " " + card.title, () => {
    chooseRoute("GET /api/bookings/:bookingId");
    field("bookingId").value = id;
    form.requestSubmit();
  });
}

function applyResponse(method, pattern, data) {
  if (pattern.endsWith("/a2a-transcript")) showTranscript(negotiationStatus, data.messages);
  const published = data?.pinned_cards?.find(card => card.type === "buy_request")?.data ?? data?.buy_request;
  if (published?.status === "published") followMatching(JSON.stringify(published.id));
  if (data?.buy_request && data.matching) followMatching(JSON.stringify(data.buy_request.id), data);
  if (pattern === "/api/trade-management/summary") {
    const counts = data.bookings.counts;
    tradeSummary.textContent = "需关注 " + data.attention_count + " 笔，谈判中 " + counts.negotiating + " 笔，已成交 " + counts.booked + " 笔，已结束 " + counts.ended + " 笔";
    tradeSummary.hidden = false;
  }
  if (pattern === "/api/trade-management/bookings") data.items.forEach(bookingLink);
  if (data?.buy_request?.revision && data.matching) {
    data.bookings.forEach(bookingLink);
    document.getElementById("request-cancellations").hidden = true;
    field("cancel_booking_ids").readOnly = false;
    field("id").value = JSON.stringify(data.buy_request.id);
    field("matching_revision").value = JSON.stringify(data.buy_request.revision);
    field("stop_matching").value = "false";
    field("cancel_booking_ids").value = "[]";
  }
  if (pattern.endsWith("/rebook") || pattern.endsWith("/reissue")) {
    const id = JSON.stringify(data.buy_request_id);
    field("id").value = id;
    actionButton(buyRequestLinks, "查看委托草稿 #" + id, () => {
      chooseRoute("GET /api/buy-requests/:id");
      field("id").value = id;
      form.requestSubmit();
    });
  }
  if (pattern === "/api/users") {
    const {listed_user_count, total_available_minutes_7d} = data.summary;
    discoverySummary.textContent = listed_user_count + " 人上架，本周可交易 " + total_available_minutes_7d + " 分钟";
    if (data.items.length) discoverySummary.textContent += " · 本页顺序 " + data.items.map(person => person.nickname).join("、");
    if (data.next_cursor) discoverySummary.textContent += " · 翻页名单自首屏起有效 30 分钟";
    discoverySummary.hidden = false;
  }
  if (pattern === listingPath && data.listing) {
    const quote = data.listing.hourly_valuation;
    listingValuation.textContent = quote ? "本人指导时价 " + (quote.suggested_hourly_rate_cents / 100).toFixed(2) + " 元/小时 · " + quote.explanation : "本人指导时价尚未生成";
    if (quote?.tag_suggestions?.length) listingValuation.textContent += "　可补充：" + quote.tag_suggestions.join(" ");
    listingValuation.hidden = false;
  }
  if (pattern.startsWith("/api/conversations")) {
    if (data?.conversation?.scene === "time_listing") sellerSessionID = JSON.stringify(data.conversation.id);
    const root = document.getElementById("conversation-result");
    root.replaceChildren();
    if (data?.conversation?.booking_id) {
      closeTradeRoom();
      field("conversationId").value = JSON.stringify(data.conversation.id);
      tradeRoom = openTradeRoom(document.getElementById("trade-room"), data, roomNavigate, booking => {
        buyRequestLinks.replaceChildren();
        applyResponse("GET", "/api/bookings/:bookingId", {booking});
      }, showSuggestion);
    } else if (tradeRoom) {
      void tradeRoom.poll();
    } else {
      showConversation(root, method, pattern, data, field, (route, send) => {
        chooseRoute(route);
        if (send) form.requestSubmit();
      }, Boolean(sellerSessionID));
    }
    if (sellerSessionID && (method === "DELETE" || sellerSaved(data))) {
      sellerSessionID = "";
      clearSellerForm();
    }
  }
  if (data?.buy_request) {
    field("id").value = JSON.stringify(data.buy_request.id);
  }
  if (["/api/buy-requests", "/api/trade-management/buy-requests"].includes(pattern) && data?.items) {
    for (const request of data.items) {
      const button = document.createElement("button");
      button.type = "button";
      const id = JSON.stringify(request.id);
      button.textContent = "#" + id + " " + (request.title || "未命名草稿");
      button.addEventListener("click", () => {
        operation.selectedIndex = operation.querySelector('[data-route="GET ' + pattern + '/:id"]').index;
        selectOperation();
        field("id").value = id;
        form.requestSubmit();
      });
      buyRequestLinks.append(button);
    }
  }
  if (data?.user) {
    identity.textContent = "当前账号 " + data.user.email + " · 用户编号 " + data.user.id;
    field("password").value = "";
  }
  if (pattern === registrationPath) {
    resetRegistration("account");
    selectOperation();
  }
  if (pattern === "/api/auth/logout") {
    identity.textContent = "当前未登录";
  }
  if ([registrationPath, "/api/auth/login", "/api/auth/logout"].includes(pattern)) {
    field("cursor").value = "";
    setNextCursor("");
    document.getElementById("file-result").replaceChildren();
    sentDrafts.clear();
    clearRoomInput();
    resetListingForms();
    home.reset(pattern !== "/api/auth/logout");
    clearBookingEditor();
  }
  if ((method !== "GET" && (pattern === listingPath || pattern.startsWith("/api/calendar/"))) || sellerSaved(data)) home.reset();
  if (data?.availability) fillAvailability(data.availability);
  if (pattern === "/api/calendar" && data?.calendar) showAvailabilityEdits(data.calendar);
  if (pattern === "/api/profile" && data?.profile) {
    const profile = data.profile;
    for (const name of ["handle", "nickname", "city", "gender", "avatar_file_id"]) {
      field(name).value = profile[name] ?? "";
    }
  }
  if (data?.booking) {
    const b = data.booking;
    const version = b.contract.versions.at(-1);
    const {attachments, duration_minutes, total_price_cents, ...terms} = version.terms;
    const id = JSON.stringify(b.id);
    if (latestContract?.id === id && latestContract.role === b.role &&
        BigInt(JSON.stringify(b.revision)) < BigInt(JSON.stringify(latestContract.revision))) return;
    latestContract = {id, role: b.role, revision: b.revision, room: JSON.stringify(b.negotiation_conversation_id), status: b.status, version: version.version_no, text: JSON.stringify(terms, null, 2)};
    const drafts = field("terms");
    const owner = [id, b.role].join("/");
    if (drafts.dataset.owner !== owner || drafts.value === drafts.defaultValue || drafts.dataset.published === "true") {
      drafts.value = drafts.defaultValue = latestContract.text;
      field("base_version_no").value = version.version_no;
    }
    drafts.dataset.owner = owner;
    drafts.dataset.published = "";
    if (drafts.dataset.rebookOwner !== owner) {
      field("client_request_id").value = "";
      drafts.dataset.rebookOwner = owner;
    }
    field("roundNo").value = b.dispute?.proposals.at(-1)?.round_no ?? "";
    field("bookingId").value = id;
    field("expected_revision").value = JSON.stringify(b.revision);
    field("versionNo").value = version.version_no;
    field("start_at").value = beijingDateTime(new Date(terms.start_at));
    field("end_at").value = beijingDateTime(new Date(terms.end_at));
    refreshDraftReview();
    showBooking(document.getElementById("booking-detail"), b, route => {
      chooseRoute(route);
      sendRequest.focus();
    });
    const links = document.getElementById("booking-detail");
    actionButton(links, "经纪人公开谈判记录", () => roomNavigate("transcript", id));
    actionButton(links, "我的谈判室", () => roomNavigate("open", JSON.stringify(b.negotiation_conversation_id)));
    if (b.chat_conversation_id) actionButton(links, "双方聊天室", () => roomNavigate("open", JSON.stringify(b.chat_conversation_id)));
    if (b.role === "buyer") actionButton(buyRequestLinks, "查看关联委托", () => {
      chooseRoute("GET /api/trade-management/buy-requests/:id");
      field("id").value = JSON.stringify(b.buy_request_id);
      form.requestSubmit();
    });
  }
  if (data && "next_cursor" in data) setNextCursor(data.next_cursor);
}

async function saveFileBinding(method, path, body) {
  const {data: saved, status} = await fileRequest(path, method, body);
  lastRequest.textContent = method + " " + path;
  requestBody.textContent = JSON.stringify(body, null, 2);
  requestDetail.hidden = false;
  statusOutput.textContent = "HTTP " + status;
  responseBody.textContent = JSON.stringify(saved, null, 2);
  return saved;
}

async function appendFiles(body, picked, purpose, draftID, currentPath, currentField) {
  if (!picked.length) return;
  let ids = body.attachment_file_ids;
  if (ids === undefined && currentPath) {
    const {data: current} = await fileRequest(currentPath);
    ids = current[currentField].attachments.map(file => file.file_id);
  }
  const all = [...(ids ?? [])];
  for (const file of picked) all.push((await uploadFile(file, purpose, draftID)).file_id);
  body.attachment_file_ids = all;
}

form.addEventListener("submit", async event => {
  event.preventDefault();
  if (controls.disabled) return;
  if (event.submitter === next) field("cursor").value = next.value;
  const { method, path: pattern, names } = selectedRequest();
  const confirmations = {
    "/api/bookings/:bookingId/dispute/settle-equally": "按五五分立即结算？",
    "/api/bookings/:bookingId/complete": "确认完成并将全额放给卖家？",
    "/api/bookings/:bookingId/cancel": "确定取消这笔交易？",
    "/api/buy-requests/:id/cancel": "确认结束委托匹配并取消勾选的交易？其余交易会保留。"
  };
  if (confirmations[pattern] && !window.confirm(confirmations[pattern])) return;
  if (pattern === registrationPath && registrationStep === "account") {
    registrationStep = "profile";
    selectOperation();
    field("register_nickname").focus();
    return;
  }
  const deletingConversation = method === "DELETE" && pattern === "/api/conversations/:conversationId";
  if (deletingConversation && field("conversationId").value !== sellerSessionID && !window.confirm("删除会话 #" + field("conversationId").value + "？消息和这段会话里尚未发布的求购草稿将一并删除。")) return;
  const panelAction = deletingConversation || pattern.endsWith("/actions") || pattern.endsWith("/retry");
  resetPreview(method + " " + pattern, "请求中…", panelAction);
  const panel = document.getElementById("conversation-result");
  panel.inert = panelAction;
  setNextCursor("");
  controls.disabled = true;
  try {
    let request;
    if (pattern === llmPath) {
      request = { path: pattern, body: await llmForm.request(event.submitter?.id === "llm-continue") };
    } else {
      request = buildRequest(method, pattern, names);
    }
    const { path, body } = request;
    const registerPhoto = pattern === registrationPath ? field("register_avatar").files[0] : null;
    const tradeFiles = names.includes("trade_files") ? [...field("trade_files").files] : [];
    const portfolioFiles = names.includes("portfolio_files") ? [...field("portfolio_files").files] : [];
    if (pattern === "/api/profile" && method === "PUT" && field("profile_photo").files[0]) {
      body.avatar_file_id = (await uploadFile(field("profile_photo").files[0], "avatar")).file_id;
      field("avatar_file_id").value = body.avatar_file_id;
    }
    if (portfolioFiles.length) await appendFiles(body, portfolioFiles, "portfolio", "", method === "PATCH" ? path : "", "listing");
    if (tradeFiles.length && pattern.endsWith("/contract-versions")) await appendFiles(body.terms, tradeFiles, "trade");
    if (tradeFiles.length && method === "PATCH") await appendFiles(body, tradeFiles, "trade", field("id").value, path, "buy_request");
    if (body?.client_message_id && latestContract?.room === field("conversationId").value) {
      const key = latestContract.room + "/" + body.client_message_id;
      if (!sentDrafts.has(key)) {
        sentDrafts.set(key, body.draft_context ?? {base_version_no: latestContract.version, changes: {}});
      }
    }
    if (sellerSessionID && (!pattern.startsWith("/api/conversations/:conversationId") || field("conversationId").value !== sellerSessionID)) {
      await leaveSellerSession();
    }
    savingSeller = pattern.endsWith("/actions") && body?.action === "save_seller_profile";
    lastRequest.textContent = method + " " + path;
    const options = { method, credentials: "same-origin" };
    if (savingSeller) options.keepalive = true;
    if (body !== undefined) {
      options.headers = { "Content-Type": "application/json" };
      options.body = JSON.stringify(body);
      const preview = { ...body };
      if ("password" in preview) preview.password = "••••••";
      requestBody.textContent = JSON.stringify(preview, (key, value) => {
        if (key === "url" && typeof value === "string" && value.startsWith("data:image/") && value.length > 160) {
          return value.slice(0, 80) + "…（" + value.length + " 字符）";
        }
        return value;
      }, 2);
      requestDetail.hidden = false;
    }
    const response = await fetch(path, options);
    lastRequest.textContent = method + " " + path;
    const raw = await response.text();
    statusOutput.textContent = "HTTP " + response.status;
    statusOutput.dataset.state = response.ok ? "success" : "error";
    responseBody.textContent = raw || "（空响应正文）";
    responseBody.hidden = false;
    let data;
    if (raw && response.headers.get("Content-Type")?.includes("application/json")) {
      try {
        data = parseExactJSON(raw);
      } catch {
        return;
      }
      responseBody.textContent = JSON.stringify(data, null, 2);
    }
    if (response.ok) {
      if (pattern.endsWith("/contract-versions") && method === "POST") field("terms").dataset.published = "true";
      if (pattern === llmPath) llmForm.receive(body, data);
      else applyResponse(method, pattern, data);
      if (registerPhoto) {
        const {handle, nickname, city, gender} = body;
        try {
          const avatar = await uploadFile(registerPhoto, "avatar");
          data = await saveFileBinding("PUT", "/api/profile", {handle, nickname, city, gender, avatar_file_id: avatar.file_id});
          applyResponse("PUT", "/api/profile", data);
        } catch (error) {
          throw new Error("账号已注册。可在保存基础资料中重试头像。 " + error.message);
        }
      }
      if (tradeFiles.length && pattern === "/api/buy-requests" && method === "POST") {
        const id = JSON.stringify(data.buy_request.id);
        const patch = {attachment_file_ids: data.buy_request.attachments.map(file => file.file_id)};
        try {
          await appendFiles(patch, tradeFiles, "trade", id);
          data = await saveFileBinding("PATCH", "/api/buy-requests/" + id, patch);
        } catch (error) {
          throw new Error("草稿 #" + id + " 已创建，可在编辑委托草稿中重试附件。 " + error.message);
        }
      }
      const businessFiles = document.getElementById("business-files");
      if (data?.profile?.avatar) {
        const image = document.createElement("img");
        image.src = data.profile.avatar;
        image.alt = data.profile.nickname + "的头像";
        image.width = 96;
        businessFiles.append(image);
      }
      for (const file of (data?.profile ?? data?.listing ?? data?.buy_request)?.attachments ?? []) {
        displayFile(businessFiles, file);
      }
      for (const name of names) if (field(name).type === "file") field(name).value = "";
      if (deletingConversation) conversationExamples.querySelector('[data-example-conversation="' + path.split("/").at(-1) + '"]')?.remove();
      if (method === "DELETE" && pattern === "/api/buy-requests/:id") {
        await refreshConversationExamples().catch(error => console.error("刷新示例会话失败", error));
      }
    }
    if (!response.ok && panelAction && data?.message) {
      const root = document.getElementById("conversation-result");
      const replyID = response.headers.get("X-Conversation-Reply-Id");
      let displayed = false;
      if (replyID) {
        const detail = await fileRequest("/api/conversations/" + encodeURIComponent(field("conversationId").value));
        applyResponse("GET", "/api/conversations/:conversationId", detail.data);
        displayed = detail.data.messages.items.some(message => String(message.id) === replyID);
      }
      root.querySelector("[role=alert]")?.remove();
      if (!displayed) {
        const error = document.createElement("p");
        error.setAttribute("role", "alert");
        error.textContent = data.message + " (" + data.code + ")";
        root.prepend(error);
      }
      root.querySelectorAll("[aria-invalid]").forEach(node => node.removeAttribute("aria-invalid"));
      const invalid = Array.from(root.querySelectorAll("[data-field]")).find(node => node.dataset.field === data.field);
      invalid?.setAttribute("aria-invalid", "true");
      if (invalid) invalid.closest("details").open = true;
    }
    if (data?.code === "calendar_slot_bound") {
      for (const booking of data.bookings) {
        const link = document.createElement("a");
        const id = JSON.stringify(booking.booking_id);
        link.href = "/api/bookings/" + id;
        link.target = "_blank";
        link.rel = "noopener";
        const start = beijingDateTime(new Date(booking.start_at)).replace("T", " ");
        const end = beijingDateTime(new Date(booking.end_at)).replace("T", " ");
        link.textContent = "#" + id + " " + booking.title + " · " + start + " 至 " + end;
        boundBookings.append(link);
      }
    }
    if (data?.code === "unauthorized") identity.textContent = "当前未登录";
  } catch (error) {
    statusOutput.textContent = "请求失败";
    statusOutput.dataset.state = "error";
    responseBody.textContent = error.message;
    responseBody.hidden = false;
  } finally {
    savingSeller = false;
    panel.inert = false;
    controls.disabled = false;
  }
});

const home = setupHomePanel({
  showProfile(id) {
    chooseRoute("GET /api/users/:userId/profile");
    field("userId").value = JSON.stringify(id);
    form.requestSubmit();
  },
  showConversation(id, result) {
    chooseRoute("GET /api/conversations/:conversationId");
    field("conversationId").value = id;
    if (sellerSaved(result)) sellerSessionID = id;
    applyResponse(result.conversation ? "GET" : "POST", "/api/conversations/:conversationId", result);
  },
  register() {
    chooseRoute("POST " + registrationPath);
    field("register_email").focus();
  },
  startListing(draft) {
    document.getElementById("listing-source").textContent = "上架原话　" + draft.text;
    chooseRoute("POST " + listingPath);
    const input = {tags: draft.tags, expected_hourly_rate_cents: draft.rate,
      availabilities: draft.availabilities, trading_preferences: draft.preferences};
    field("listing_create").value = JSON.stringify(input, null, 2);
    field("listing_create").focus();
  },
  showExchange(method, path, body, status, result) {
    resetPreview(method + " " + path, "HTTP " + status, false);
    statusOutput.dataset.state = status < 400 ? "success" : "error";
    requestDetail.hidden = !body;
    requestBody.textContent = body ? JSON.stringify(body, null, 2) : "";
    responseBody.textContent = JSON.stringify(result, null, 2);
    responseBody.hidden = false;
  }
});
