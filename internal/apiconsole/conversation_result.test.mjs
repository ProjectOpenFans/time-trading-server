import assert from "node:assert/strict";
import test from "node:test";
import {sellerSaved} from "./web/conversation.js";

test("the seller editor closes on a committed button or spoken save", () => {
  const card = {type: "action_result", data: {action: "save_seller_profile", result: "saved"}};
  for (const origin of ["message", "reply"]) {
    assert.equal(sellerSaved({[origin]: {cards: [card]}}), true);
  }
  assert.equal(sellerSaved({reply: {cards: [{...card, data: {...card.data, result: "failed"}}]}}), false);
  assert.equal(sellerSaved({message: {cards: []}, reply: null}), false);
});
