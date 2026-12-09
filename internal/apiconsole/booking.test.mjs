import assert from "node:assert/strict";
import test from "node:test";
import {canApplySuggestion, draftContext, rebaseTerms} from "./web/booking.js";

test("a private draft keeps its edits and takes other fields from the latest contract", () => {
  const base = {title: "原题", details: "原说明", attachment_file_ids: ["original-file"]};
  const draft = {...base, title: "我修改的题目"};
  const latest = {title: "新题", details: "对方补的说明", attachment_file_ids: []};
  assert.deepEqual(rebaseTerms(base, draft, latest), {...latest, title: draft.title});
  assert.equal(base.title, "原题");
  assert.equal(latest.title, "新题");
  assert.throws(() => rebaseTerms(base, null, latest));
});

test("a private suggestion can be applied only to its original published version and local edits", () => {
  const base = {title: "公开标题", details: "公开说明", attachment_file_ids: []};
  const manual = {...base, title: "我的标题"};
  const sent = draftContext(base, manual, 2);
  assert.deepEqual(sent, {base_version_no: 2, changes: {title: manual.title}});
  const patch = {base_version_no: 2, changes: {details: "建议内容"}};
  assert.ok(canApplySuggestion(patch, sent, draftContext(base, manual, 2), 2));
  assert.equal(canApplySuggestion(patch, sent, draftContext(base, {...manual, details: "后续手改"}, 2), 2), false);
  assert.equal(canApplySuggestion(patch, sent, sent, 3), false);
  assert.equal(canApplySuggestion(patch, undefined, sent, 2), false);
  assert.throws(() => draftContext(base, {title: "缺少字段"}, 2));
});
