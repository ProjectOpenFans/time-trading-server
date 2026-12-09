import {roomDraftPanel} from "./room-draft.js";
import {bookingStages} from "./booking.js";
import {parseLLMJSON} from "./llm.js";

const numberText = value => JSON.stringify(value);
const idValue = value => BigInt(numberText(value));

function element(tag, text) {
  const node = document.createElement(tag);
  if (text !== undefined) node.textContent = text;
  return node;
}

async function request(path, signal, body, method = "PUT") {
  const options = {signal, credentials: "same-origin"};
  if (body) Object.assign(options, {method, headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)});
  const response = await fetch(path, options);
  const data = parseLLMJSON(await response.text());
  if (!response.ok) throw Object.assign(new Error(data.message), {status: response.status});
  return data;
}

export function openTradeRoom(root, detail, navigate, onBooking) {
  const conversation = detail.conversation;
  const discussion = conversation.scene === "discussion";
  const id = numberText(conversation.id);
  const path = "/api/conversations/" + id;
  const abort = new AbortController();
  const bookingPath="/api/bookings/"+numberText(conversation.booking_id);
  const draftRoot=element("section");
  const panel=discussion ? null : roomDraftPanel(draftRoot,bookingPath,(p,b,m)=>request(p,abort.signal,b,m),refreshBooking,id=>navigate("open",id));
  let cursor = "0";
  let oldest;
  let acknowledged = BigInt(numberText(detail.self_last_read_message_id ?? 0));
  let visibleThrough = null;
  let reading = false;
  let polling = false;
  let timer;
  let lastBooking = "";
  let bookingDetail;
  let draftKey = "";
  const presented = new Set();
  let last;
  let state = conversation;
  const status = element("p");
  const error = element("p");
  const history = element("div");
  const send = element("button", discussion ? "发送聊天消息" : "询问经纪人");
  const retry = element("button", "重试这条消息的回复");
  const openBooking = element("button", "查看交易详情");
  const transcript = element("button", "经纪人公开谈判记录");
  transcript.type = "button";
  transcript.onclick = () => navigate("transcript", numberText(conversation.booking_id));
  const older = element("button", "加载更早消息");
  older.hidden = !detail.messages.has_more;
  for (const button of [send, retry, openBooking, older]) button.type = "button";
  send.onclick = () => navigate("send", id);
  retry.onclick = () => navigate("retry", id, numberText(last.id));
  openBooking.onclick = () => navigate("booking", numberText(conversation.booking_id));
  root.replaceChildren(element("h3", discussion ? "双方聊天室" : "我的私有谈判室"), status, send, retry, openBooking, transcript, draftRoot, older, history, error);

  function controls() {
    send.hidden = state.read_only;
    retry.hidden = discussion || state.read_only || !last?.client_message_id || numberText(last.sender_participant_id) !== numberText(detail.self_participant_id);
    for (const button of history.querySelectorAll("[data-room-action]")) {
      button.disabled = state.read_only || !bookingDetail || bookingDetail.status !== "negotiating" ||
        button.dataset.version !== String(bookingDetail.contract.current_version_no) ||
        Boolean(button.dataset.revision && button.dataset.revision !== numberText(bookingDetail.revision));
    }
    for (const title of history.querySelectorAll("[data-report-version]")) {
      const version = title.dataset.reportVersion;
      const historical = bookingDetail && version !== String(bookingDetail.contract.current_version_no);
      const closed = bookingDetail && bookingDetail.status !== "negotiating";
      title.textContent = "第 " + version + " 版" + (historical ? "（历史版本）" : closed ? "（签署前的记录）" : "") + " · ";
    }
    status.textContent = "交易 #" + numberText(state.booking_id) + " · " + (bookingStages[state.booking_status] ?? state.booking_status) + (state.read_only ? " · 已归档" : "")
      + (state.chat_closes_at ? " · 聊天截止 " + new Date(state.chat_closes_at).toLocaleString("zh-CN") : "");
  }

  async function markVisible() {
    if (!discussion || reading || document.hidden || visibleThrough === null || idValue(visibleThrough) <= acknowledged || abort.signal.aborted) return;
    reading = true;
    try {
      const read = await request(path + "/read", abort.signal, {last_read_message_id: visibleThrough});
      acknowledged = idValue(read.last_read_message_id);
    } catch (e) {
      if (!abort.signal.aborted) error.textContent = e.message;
      return;
    } finally {
      reading = false;
    }
    void markVisible();
  }

  const observer = discussion ? new IntersectionObserver(entries => {
    if (document.hidden) return;
    for (const entry of entries) {
      if (entry.isIntersecting && entry.intersectionRect.height > 0 && entry.intersectionRect.width > 0) {
        const observed = parseLLMJSON(entry.target.dataset.message);
        if (visibleThrough === null || idValue(observed) > idValue(visibleThrough)) visibleThrough = observed;
      }
    }
    void markVisible();
  }) : null;

  function renderMessage(m) {
    const article = element("article");
    const own = numberText(m.sender_participant_id) === numberText(detail.self_participant_id);
    article.append(element("strong", own ? "我" : discussion ? "对方" : "经纪人"), element("p", m.text));
    for (const card of m.cards) {
      if (!panel) continue;
      if (card.type === "contract_draft_patch") {
        article.append(element("small","已保存的私有改动 · 基于第 "+card.data.base_version_no+" 版"),element("pre",JSON.stringify(card.data.changes,null,2)));
      } else if (card.type === "contract_version") {
        const title = element("strong");
        title.dataset.reportVersion = String(card.data.version_no);
        article.prepend(title);
        const terms = card.data.terms;
        if (terms) {
          const at = date => new Date(date).toLocaleString("zh-CN", {timeZone:"Asia/Shanghai", hour12:false});
          const price = cents => (cents / 100).toLocaleString("zh-CN", {maximumFractionDigits:2});
          article.append(element("b", terms.title), element("p", at(terms.start_at) + " 至 " + at(terms.end_at)),
            element("p", (terms.meeting_mode === "online" ? "线上" : terms.location) + " · " + terms.duration_minutes + " 分钟 · ¥" +
              price(terms.hourly_rate_cents) + "/时 · 合计 ¥" + price(terms.total_price_cents)));
        }
      } else if (card.type === "contract_time_picker" || card.type === "contract_payment_confirmation") {
        const payment = card.type === "contract_payment_confirmation";
        const btn=element("button",payment ? "接受并付款" : "打开时间轴");
        btn.type="button";
        btn.dataset.roomAction = payment ? "payment" : "time";
        btn.dataset.version = String(card.data.version_no ?? card.data.base_version_no);
        if (payment) btn.dataset.revision=numberText(card.data.expected_revision);
        btn.onclick=async()=>{ try { await (payment ? panel.pay(card.data) : panel.chooseTime(card.data.date)); } catch(e) {error.textContent=e.message;} };
        article.append(btn);
      }
    }
    article.dataset.message = numberText(m.id);
    observer?.observe(article);
    return article;
  }

  function append(messages) {
    for (const m of messages) {
      if (idValue(m.id) <= BigInt(cursor)) continue;
      history.append(renderMessage(m));
      cursor = numberText(m.id);
      oldest ??= cursor;
      if (discussion || m.client_message_id || m.reply_to_id || m.client_action_id) last = m;
    }
    controls();
  }

  older.onclick = async () => {
    older.disabled = true;
    try {
      const page = await request(path + "/messages?before_id=" + oldest, abort.signal);
      if (abort.signal.aborted) return;
      history.prepend(...page.items.map(renderMessage));
      if (page.items.length) oldest = numberText(page.items[0].id);
      older.hidden = !page.has_more;
      controls();
    } catch (e) {
      if (!abort.signal.aborted) error.textContent = e.message;
    } finally {
      older.disabled = false;
    }
  };

  async function refreshBooking() {
    const data = await request(bookingPath, abort.signal);
    if (abort.signal.aborted || document.hidden) return;
    if (bookingDetail && idValue(data.booking.revision) < idValue(bookingDetail.revision)) return bookingDetail;
    bookingDetail = data.booking;
    onBooking(data.booking);
    lastBooking = numberText(data.booking.revision) + "/" + data.booking.status;
    await refreshDraft();
    controls();
    return data.booking;
  }

  async function refreshDraft() {
    if (!panel || !bookingDetail) return;
    const b = bookingDetail;
    const {draft} = await request(bookingPath + "/negotiation-draft", abort.signal);
    if (abort.signal.aborted || b !== bookingDetail) return;
    const key = [numberText(b.revision), numberText(draft.revision), draft.base_version_no, draft.stale].join("/");
    if (key === draftKey) return;
    draftKey = key;
    panel.display(b, draft);
  }

  async function presentReply(message) {
    const key = numberText(message.id);
    if (!panel || presented.has(key)) return;
    const card = message.cards.find(c => ["contract_time_picker", "contract_payment_confirmation"].includes(c.type));
    if (!card) return;
    presented.add(key);
    try {
      const b = await refreshBooking();
      if (!b || abort.signal.aborted || b.status !== "negotiating" || b.contract.current_version_no !== (card.data.version_no ?? card.data.base_version_no)) return;
      if (card.type === "contract_time_picker") await panel.chooseTime(card.data.date);
      else panel.pay(card.data);
    } catch (e) {
      if (!abort.signal.aborted) error.textContent = e.message;
    }
  }

  async function poll() {
    if (abort.signal.aborted || document.hidden || polling) return;
    polling = true;
    clearTimeout(timer);
    try {
      let more;
      do {
        const page = await request(path + "/messages?after_id=" + cursor, abort.signal);
        if (abort.signal.aborted || document.hidden) break;
        state = page.room;
        append(page.items);
        const version = numberText(state.booking_revision) + "/" + state.booking_status;
        if (lastBooking !== version) {
          await refreshBooking();
        } else if (panel && state.booking_status === "negotiating") {
          await refreshDraft();
        }
        more = page.has_more;
      } while (more && !document.hidden);
      error.textContent = "";
      void markVisible();
    } catch (e) {
      if (!abort.signal.aborted) error.textContent = e.message;
      if ([401, 404].includes(e.status)) {
        close();
        root.textContent = e.message;
      }
    } finally {
      polling = false;
      if (!document.hidden && !abort.signal.aborted) timer = setTimeout(poll, 2000);
    }
  }

  function visibility() {
    clearTimeout(timer);
    if (document.hidden) return;
    for (const item of history.children) {
      const rect = item.getBoundingClientRect();
      if (rect.bottom > 0 && rect.top < window.innerHeight) {
        observer?.unobserve(item);
        observer?.observe(item);
      }
    }
    void poll();
  }

  function close() {
    abort.abort();
    clearTimeout(timer);
    observer?.disconnect();
    document.removeEventListener("visibilitychange", visibility);
    window.removeEventListener("focus", poll);
    root.replaceChildren();
  }

  append(detail.messages.items);
  document.addEventListener("visibilitychange", visibility);
  window.addEventListener("focus", poll);
  void poll();
  return {id, poll, presentReply, editDraft:()=>panel?.focus(), close};
}
