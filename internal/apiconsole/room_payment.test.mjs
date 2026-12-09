import assert from "node:assert/strict";
import test from "node:test";
import {confirmRoomPayment} from "./web/room-draft.js";

test("the final buyer can close, sign without paying, or sign and open the paid discussion", async t => {
  const elements = () => ({
    children: [],
    append(...items) { this.children.push(...items); },
    querySelector() { return this.children.find(e => e.open); },
    showModal() { this.open = true; },
    close() { this.open = false; this.onclose(); },
    remove() {}
  });
  globalThis.document = {createElement: elements};
  t.after(() => { delete globalThis.document; });
  const booking = {id: 8, revision: 4, status: "negotiating"};
  const card = {version_no: 2, expected_revision: 4, total_price_cents: 12000};
  for (const [choice, outcome] of [
    ["再想想", "closed"],
    ["确认签署，模拟支付失败", "signed"],
    ["确认签署并模拟付款", "payment error"],
    ["确认签署并模拟付款", "paid"]
  ]) {
    const root = elements();
    const requests = [];
    const notices = [];
    let refreshed = 0, discussion;
    const call = async (path, body, method) => {
      requests.push([path, body, method]);
      if (path.endsWith("/accept")) return {booking: {revision: 5}};
      if (outcome === "payment error") throw new Error("支付失败");
      return {booking: {chat_conversation_id: 21}};
    };
    const show = () => confirmRoomPayment(root, booking, card, call, () => { refreshed++; },
      id => { discussion = id; }, text => { if (text) notices.push(text); });
    show();
    show();
    assert.equal(root.children.length, 1);
    assert.deepEqual(requests, []);
    await root.children[0].children.find(e => e.textContent === choice).onclick();
    const expected = [];
    if (outcome !== "closed") expected.push(["/api/bookings/8/contract-versions/2/accept", {expected_revision: 4}, "POST"]);
    if (outcome === "payment error" || outcome === "paid") expected.push(["/api-console/bookings/8/simulate-payment", {expected_revision: 5}, "POST"]);
    assert.deepEqual(requests, expected);
    assert.equal(refreshed, Number(outcome === "signed" || outcome === "payment error"));
    assert.equal(discussion, outcome === "paid" ? "21" : undefined);
    assert.deepEqual(notices, outcome === "payment error" ? ["支付失败"] : []);
  }
  assert.throws(() => confirmRoomPayment(elements(), {...booking, revision: 5}, card), /合同已更新/);
});
