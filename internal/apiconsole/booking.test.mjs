import assert from "node:assert/strict";
import test from "node:test";
import {rebaseTerms} from "./web/booking.js";

test("a private draft keeps its edits and takes other fields from the latest contract", () => {
  const base = {title: "原题", details: "原说明", attachments: [{name: "原附件"}]};
  const draft = {...base, title: "我修改的题目"};
  const latest = {title: "新题", details: "对方补的说明", attachments: []};
  assert.deepEqual(rebaseTerms(base, draft, latest), {...latest, title: draft.title});
  assert.equal(base.title, "原题");
  assert.equal(latest.title, "新题");
  assert.throws(() => rebaseTerms(base, null, latest));
});
