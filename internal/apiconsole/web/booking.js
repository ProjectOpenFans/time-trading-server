import {displayFile} from "./files.js";

const bookingPath = "POST /api/bookings/:bookingId";
const actions = {
  propose_version: ["发出新版", bookingPath + "/contract-versions"],
  accept_version: ["签署此版", bookingPath + "/contract-versions/:versionNo/accept"],
  pay: ["模拟付款", "POST /api-console/bookings/:bookingId/simulate-payment"],
  cancel: ["取消交易", bookingPath + "/cancel"],
  complete: ["确认完成", bookingPath + "/complete"],
  open_dispute: ["发起争议", bookingPath + "/dispute"],
  counter_proposal: ["提出另一种分法", bookingPath + "/dispute/proposals"],
  accept_proposal: ["接受当前分法", bookingPath + "/dispute/proposals/:roundNo/accept"],
  settle_equally: ["按五五分结算", bookingPath + "/dispute/settle-equally"],
  rebook: ["再约一次", bookingPath + "/rebook"]
};
export const bookingStages = {negotiating:"谈判中", awaiting_payment:"待付款", scheduled:"待开始", in_progress:"进行中", awaiting_release:"待放款", disputed:"争议中", completed:"已完成", settled:"已结算", cancelled:"已取消"};
const roles = {buyer:"买家", seller:"卖家", broker:"经纪人", system:"系统"};
const bases = {buyer_confirmed:"买家确认完成", auto_release:"到期自动放款", cancel_refund:"取消并全额退款", proposal_accepted:"接受提案", response_timeout:"回应超时，接受提案", equal_split:"买家确认五五分"};
const events = {version_published:"发出合同",version_signed:"签署合同",finalized:"合同定稿",paid:"已付款",service_started:"服务开始",service_ended:"服务结束",dispute_proposed:"提出争议分法",settled:"资金结算",cancelled:"交易取消"};
const deadlines = {negotiation_expiry:"谈判截止", payment_expiry:"付款截止", auto_release:"自动放款", dispute_response:"争议回应截止"};
const cancellations = {negotiation_expired:"谈判到期", payment_expired:"付款到期", party_cancelled:"主动取消"};
const blocked = {cancel_deadline_passed:"距开始不足 24 小时", offer_limit_reached:"已用完三次发版名额", slot_unavailable:"时段已不可用", buyer_calendar_conflict:"买家日历冲突", seller_calendar_conflict:"卖家日历冲突"};
const money = new Intl.NumberFormat("zh-CN", {style:"currency", currency:"CNY"});
const time = value => new Date(value).toLocaleString("zh-CN", {timeZone:"Asia/Shanghai",hour12:false});
const amount = cents => money.format(cents / 100);

function append(parent, tag, text) {
  const node = document.createElement(tag);
  node.textContent = text;
  parent.append(node);
  return node;
}

export function rebaseTerms(base, draft, latest) {
  if (!draft || typeof draft !== "object" || Array.isArray(draft)) throw new Error("合同条款须为 JSON 对象。");
  const rebased = {...latest};
  for (const key of new Set([...Object.keys(base), ...Object.keys(draft)])) {
    if (JSON.stringify(base[key]) !== JSON.stringify(draft[key])) {
      if (Object.hasOwn(draft, key)) rebased[key] = draft[key];
      else delete rebased[key];
    }
  }
  return rebased;
}

function canonicalJSON(value) {
  return JSON.stringify(value, (_, v) => {
    if (v && typeof v === "object" && !Array.isArray(v) && !JSON.isRawJSON?.(v)) {
      return Object.fromEntries(Object.keys(v).sort().map(key => [key, v[key]]));
    }
    return v;
  });
}

export function draftContext(base, draft, version) {
  if (!draft || typeof draft !== "object" || Array.isArray(draft) ||
      canonicalJSON(Object.keys(base).sort()) !== canonicalJSON(Object.keys(draft).sort())) throw new Error("请保留完整的合同字段。");
  const changes = {};
  for (const key of Object.keys(base)) {
    if (canonicalJSON(base[key]) !== canonicalJSON(draft[key])) changes[key] = draft[key];
  }
  return {base_version_no: version, changes};
}

export function canApplySuggestion(patch, sent, current, publishedVersion) {
  return Boolean(current && sent && patch.base_version_no === publishedVersion &&
    current.base_version_no === publishedVersion && canonicalJSON(sent) === canonicalJSON(current));
}

function showChanges(card, before, after) {
  const terms = {
    title: ["标题"], details: ["详情"], start_at: ["开始时间", time], end_at: ["结束时间", time],
    hourly_rate_cents: ["时价", amount], total_price_cents: ["总价", amount],
    meeting_mode: ["会面方式", mode => mode === "online" ? "线上" : "线下"], location: ["地点"],
    attachments: ["附件", files => files.map(f => f.name + "（" + f.url + "，" + f.size_bytes + " 字节）").join("、") || "无"]
  };
  const diff = append(card, "details", "");
  append(diff, "summary", "与上一版对比");
  for (const [key, [label, format = value => value ?? "无"]] of Object.entries(terms)) {
    if (JSON.stringify(before[key]) !== JSON.stringify(after[key])) {
      append(diff, "p", label + "　" + format(before[key]) + " → " + format(after[key]));
    }
  }
}

export function showBooking(root, booking, select) {
  root.replaceChildren();
  const {contract, dispute, settlement, next_deadline: deadline} = booking;
  append(root, "h3", contract.versions.at(-1).terms.title + " · " + bookingStages[booking.status]);
  if (deadline) append(root, "p", deadlines[deadline.kind] + " " + time(deadline.at));
  for (const [i, version] of contract.versions.entries()) {
    const card = append(root, "details", "");
    const t = version.terms;
    append(card, "summary", "第 " + version.version_no + " 版 · " + t.title + " · " + amount(t.total_price_cents));
    append(card, "p", time(t.start_at) + " 至 " + time(t.end_at) + "，" + (t.location ?? "线上") + "，" + amount(t.hourly_rate_cents) + "/时");
    append(card, "p", t.details);
    for (const attachment of t.attachments) displayFile(card, attachment);
    for (const [role, at] of Object.entries(version.accepted_at)) append(card, "p", roles[role] + (at ? "已签署 " + time(at) : "尚未签署"));
    if (i > 0) showChanges(card, contract.versions[i - 1].terms, t);
  }
  if (dispute) {
    append(root, "p", "争议原因　" + dispute.reason);
    for (const p of dispute.proposals) append(root, "p", roles[p.proposed_by] + "方案　买家退回 " + amount(p.buyer_refund_cents) + "，卖家获得 " + amount(p.seller_payout_cents));
  }
  if (settlement) append(root, "p", bases[settlement.basis] + "　买家退回 " + amount(settlement.buyer_refund_cents) + "，卖家获得 " + amount(settlement.seller_payout_cents));
  if (booking.cancellation) append(root, "p", roles[booking.cancellation.by] + " · " + cancellations[booking.cancellation.reason] + "　" + time(booking.cancellation.at));
  if (booking.chat_closes_at) append(root, "p", "聊天室关闭时间　" + time(booking.chat_closes_at));
  const history = append(root, "details", "");
  append(history, "summary", "交易记录");
  const list = append(history, "ol", "");
  for (const event of booking.timeline) {
    const ref = event.version_no ? "第 " + event.version_no + " 版" : event.round_no ? "第 " + event.round_no + " 轮" : "";
    append(list, "li", time(event.at) + "　" + roles[event.actor] + " · " + events[event.kind] + " " + ref);
  }
  const buttons = append(root, "div", "");
  buttons.className = "example-buttons";
  for (const action of booking.actions) {
    let [name, route] = actions[action.name];
    if (action.name === "accept_version" && booking.role === "buyer" && booking.contract.versions.at(-1).accepted_at.seller) name = "接受并付款";
    const label = action.enabled ? name : name + "（" + (blocked[action.reason] ?? action.reason) + "）";
    const button = append(buttons, "button", label);
    button.type = "button";
    button.disabled = !action.enabled;
    button.onclick = () => select(route);
  }
}

export function showTranscript(root, messages) {
  root.replaceChildren();
  append(root, "h3", "经纪人公开谈判记录");
  if (!messages.length) append(root, "p", "这笔交易没有公开谈判记录。");
  for (const item of messages) {
    const row = append(root, "details", "");
    append(row, "summary", "第 " + item.round_no + " 轮 · " + roles[item.side] + "经纪人 · " + item.summary);
    append(row, "p", time(item.at));
    append(row, "p", item.message);
  }
}
