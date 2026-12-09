import {parseLLMJSON} from "./llm.js";
import {uploadFile} from "./files.js";

function node(tag, text) {
  const n = document.createElement(tag);
  if (text !== undefined) n.textContent = text;
  return n;
}

function button(text, run, report) {
  const b = node("button", text);
  b.type = "button";
  b.onclick = async () => {
    b.disabled = true;
    try {
      report("");
      await run();
    } catch (e) {
      report(e.message);
    } finally {
      b.disabled = false;
    }
  };
  return b;
}

const stamp = value => new Date(Date.parse(value) + 8 * 3600000).toISOString().slice(0, 16);
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

export function confirmRoomPayment(root, booking, card, call, refresh, openChat, report) {
  if (!booking || booking.status !== "negotiating" || !same(card.expected_revision, booking.revision)) {
    throw new Error("合同已更新，请核对最新版。");
  }
  if (root.querySelector("dialog[open]")) return;
  const dialog = node("dialog");
  const finish = async simulate => {
    dialog.close();
    const id = JSON.stringify(booking.id);
    const signed = await call("/api/bookings/" + id + "/contract-versions/" + card.version_no + "/accept", {expected_revision: card.expected_revision}, "POST");
    if (simulate) {
      try {
        const paid = await call("/api-console/bookings/" + id + "/simulate-payment", {expected_revision: signed.booking.revision}, "POST");
        if (paid.booking.chat_conversation_id) {
          openChat(JSON.stringify(paid.booking.chat_conversation_id));
          return;
        }
      } catch (e) {
        await refresh();
        throw e;
      }
    }
    await refresh();
  };
  dialog.append(node("h3", "接受并付款"), node("p", "第 " + card.version_no + " 版，合计 ¥" + (card.total_price_cents / 100).toFixed(2)),
    button("再想想", () => dialog.close(), report), button("确认签署并模拟付款", () => finish(true), report),
    button("确认签署，模拟支付失败", () => finish(false), report));
  dialog.onclose = () => dialog.remove();
  root.append(dialog);
  dialog.showModal();
}

export function roomDraftPanel(root, path, call, refresh, openChat) {
  let booking, saved, editing, dirty = false, reviewing = false;
  const text = node("textarea");
  text.rows = 5;
  const label = node("label", "我的未发改动（JSON）");
  label.append(text);
  const notice = node("p"), error = node("p"), review = node("div"), picker = node("section");
  const attachments = node("div"), upload = node("input");
  upload.type = "file";
  upload.multiple = true;
  const stagedNames = new Map();
  const report = msg => {error.textContent = msg;};
  text.oninput = () => {dirty = true;};
  const current = () => booking.contract.versions.at(-1);
  const attachmentIDs = patch => patch.attachment_file_ids ?? current().terms.attachment_file_ids;
  function renderAttachments(patch) {
    attachments.replaceChildren();
    if (editing.stale) return;
    for (const f of [...current().terms.attachments, ...(saved.attachments ?? [])]) stagedNames.set(f.file_id, f.name);
    for (const id of attachmentIDs(patch)) {
      const title = stagedNames.get(id) ?? id;
      attachments.append(button("移除 " + title, async () => {
        const changes = parseLLMJSON(text.value);
        changes.attachment_file_ids = attachmentIDs(changes).filter(value => value !== id);
        text.value = JSON.stringify(changes, null, 2);
        dirty = true;
        await save();
      }, report));
    }
  }
  const addFiles = async () => {
    if (editing.stale) throw new Error("请先核对新版和草稿。");
    if (!upload.files.length) throw new Error("请先选择附件。");
    const files = Array.from(upload.files);
    const revision = editing.revision;
    const base = editing.base_version_no;
    const changes = parseLLMJSON(text.value);
    const values = [...attachmentIDs(changes)];
    if (files.length + values.length > 9) throw new Error("合同最多可放 9 个附件。");
    for (const file of files) {
      const saved = await uploadFile(file, "trade");
      values.push(saved.file_id);
      stagedNames.set(saved.file_id, saved.name);
    }
    if (!same(editing.revision, revision) || editing.base_version_no !== base || editing.stale) throw new Error("草稿已更新，请重新核对附件。");
    const latest = parseLLMJSON(text.value);
    if (!same(attachmentIDs(latest), attachmentIDs(changes))) throw new Error("附件列表已更新，请重新核对。");
    latest.attachment_file_ids = values;
    text.value = JSON.stringify(latest, null, 2);
    dirty = true;
    await save();
    upload.value = "";
  };
  const save = async () => {
    if (!editing || booking.status !== "negotiating") throw new Error("请重新读取当前合同。");
    if (editing.stale && !reviewing) throw new Error("请先核对旧稿中要带入的字段。");
    const patch = parseLLMJSON(text.value);
    const res = await call(path + "/negotiation-draft", {
      expected_draft_revision: editing.revision,
      base_version_no: editing.base_version_no,
      changes: patch
    }, "PUT");
    dirty = reviewing = false;
    display(booking, res.draft);
  };
  const send = async () => {
    if (dirty) await save();
    if (editing.stale) throw new Error("请先核对旧稿。");
    await call(path + "/negotiation-draft/send", {expected_revision: booking.revision, expected_draft_revision: editing.revision}, "POST");
    dirty = false;
    await refresh();
  };
  const restore = () => {
    dirty = reviewing = false;
    display(booking, saved);
  };
  const discard = async () => {
    const res = await call(path + "/negotiation-draft", {expected_draft_revision: editing.revision, base_version_no: current().version_no, changes:{}}, "PUT");
    dirty = reviewing = false;
    display(booking, res.draft);
    await refresh();
  };
  function display(b, d) {
    if (saved && (BigInt(JSON.stringify(d.revision)) < BigInt(JSON.stringify(saved.revision)) ||
        BigInt(JSON.stringify(b.revision)) < BigInt(JSON.stringify(booking.revision)))) return;
    booking = b;
    saved = d;
    root.hidden = b.status !== "negotiating";
    if (root.hidden) {picker.replaceChildren(); return;}
    if (dirty && editing) {
      if (!same(editing.revision, d.revision) || !same(editing.base_version_no, current().version_no)) {
        notice.textContent = "合同或草稿有更新。当前输入已保留，重新读取后可以核对。";
      }
      return;
    }
    editing = d;
    text.value = JSON.stringify(d.changes, null, 2);
    renderAttachments(d.changes);
    notice.textContent = d.stale ? "对方已发新版。勾选旧草稿中仍要带入的字段。" : "草稿基于第 " + d.base_version_no + " 版";
    review.replaceChildren();
    if (d.stale) {
      const fields = new Map();
      for (const [key, value] of Object.entries(d.changes)) {
        const box = node("input");
        box.type = "checkbox";
        const row = node("label");
        row.append(box, key + "　旧稿 " + JSON.stringify(value) + "　最新版 " + JSON.stringify(current().terms[key]));
        review.append(row);
        fields.set(key, box);
      }
      review.append(button("带入选中改动", () => {
        const selected = {};
        for (const [key, box] of fields) {
          if (box.checked) selected[key] = d.changes[key];
        }
        text.value = JSON.stringify(selected, null, 2);
        editing = {...d, base_version_no: current().version_no};
        reviewing = dirty = true;
        review.replaceChildren();
        notice.textContent = "已核对，保存后可发出新版。";
      }, report));
    }
  }

  async function chooseTime(requestedDate) {
    if (!booking || booking.status !== "negotiating" || editing.stale) throw new Error("请先核对当前正式版和草稿。");
    const date = node("input");
    date.type = "date";
    const start = node("input");
    start.type = "datetime-local";
    const patch = parseLLMJSON(text.value);
    const terms = current().terms;
    const begin = patch.start_at ?? terms.start_at;
    const end = patch.end_at ?? terms.end_at;
    date.value = requestedDate || stamp(begin).slice(0, 10);
    start.value = date.value + "T" + stamp(begin).slice(11);
    const duration = Date.parse(end) - Date.parse(begin);
    const slots = node("div");
    const load = async () => {
      const day = date.value;
      const from = day + "T00:00:00+08:00";
      const to = new Date(Date.parse(from) + 86400000).toISOString();
      const data = await call("/api/users/" + JSON.stringify(booking.seller.user_id) + "/calendar?" + new URLSearchParams({from, to}));
      if (day !== date.value) return;
      slots.replaceChildren();
      for (const s of data.calendar.available_slots) {
        const short = Date.parse(s.end_at) - Date.parse(s.start_at) < duration;
        const pick = button(stamp(s.start_at).slice(11) + "–" + stamp(s.end_at).slice(11) + (short ? "（时长不足）" : ""), () => { start.value = stamp(s.start_at); }, report);
        pick.disabled = short && booking.role === "buyer";
        slots.append(pick);
      }
      if (!slots.children.length) slots.textContent = "当天没有公开空档。";
    };
    date.onchange = () => {
      start.value = date.value + "T" + (start.value.slice(11) || "09:00");
      void load().catch(e => report(e.message));
    };
    const beginLabel = node("label", "开始时间（北京时间）");
    beginLabel.append(start);
    picker.replaceChildren(node("h4", "选择连续时段"), date, slots, beginLabel, button("保存选定的时间", async () => {
      if (!start.value) throw new Error("请选择开始时间。");
      const at = start.value + ":00+08:00";
      const changes = parseLLMJSON(text.value);
      changes.start_at = at;
      changes.end_at = new Date(Date.parse(at) + duration).toISOString();
      text.value = JSON.stringify(changes, null, 2);
      dirty = true;
      await save();
      picker.replaceChildren();
    }, report));
    await load();
  }

  const pay = card => confirmRoomPayment(root, booking, card, call, refresh, openChat, report);
  root.append(label,notice,review,button("保存私有草稿",save,report),button("发出并签署新版",send,report),
    button("放弃改动",discard,report),button("重新读取",restore,report),button("选择时间",chooseTime,report),picker,
    node("h4", "合同附件"), attachments, upload, button("添加到私有草稿", addFiles, report), error);
  root.hidden = true;
  return {display, chooseTime, pay, focus: () => text.focus()};
}
