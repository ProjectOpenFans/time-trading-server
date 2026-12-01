import assert from "node:assert/strict";
import test from "node:test";
import {editorForm} from "./web/conversation.js";

function fields(...values) {
  const nodes = values.map(value => ({value}));
  return {nodes, querySelectorAll() { return nodes; }};
}

test("final submission uses the displayed version and requires all edited sections to be staged", () => {
  const requests = [];
  const submit = (...args) => requests.push(args);
  const form = editorForm("before", submit);
  const title = fields("旧标题");
  const price = fields("50000", "60");
  form.track("contract", title);
  form.track("price", price);
  title.nodes[0].value = "新标题";
  price.nodes[0].value = "80000";
  assert.equal(form.confirm("publish_buy_request"), false);
  assert.deepEqual(requests, []);

  form.stage("contract", "edit_draft", {title: "新标题"});
  const [action, data, remaining] = requests.pop();
  assert.equal(action, "edit_draft");
  assert.deepEqual(data, {title: "新标题"});
  const refreshed = editorForm("after", submit, remaining);
  const newPrice = fields("50000", "90");
  refreshed.track("price", newPrice);
  assert.deepEqual(newPrice.nodes.map(n => n.value), ["80000", "90"]);
  assert.equal(refreshed.confirm("publish_buy_request"), false);
  newPrice.nodes[0].value = "50000";
  assert.equal(refreshed.confirm("publish_buy_request"), true);
  assert.deepEqual(requests, [["publish_buy_request", {expected_version: "after"}]]);
});

test("removing a candidate and changing a seller slot both require staging", () => {
  for (const action of ["publish_buy_request", "save_seller_profile"]) {
    const times = fields("start", "end");
    const form = editorForm("version", () => assert.fail("submitted unstaged inputs"));
    form.track("times", times);
    if (action === "publish_buy_request") times.nodes.splice(0);
    else times.nodes[1].value = "later";
    assert.equal(form.confirm(action), false);
  }
});
