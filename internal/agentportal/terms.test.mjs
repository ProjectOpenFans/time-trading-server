import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import test from "node:test";
import {schemaDraft} from "./web/contracts.js";
import {makeDraft} from "./web/editors.js";
import {sceneTerms, searchTerms} from "./web/terms.js";

function asset(path) {
  return JSON.parse(readFileSync(new URL("../agent/" + path, import.meta.url), "utf8"));
}
function scene(id) {
  return makeDraft("scene", {id, config:asset("scenes/" + id + "/agent.json"), prompt:""});
}
const resources = {groups:asset("portal/terms.json"), tools:[], skills:[]};

test("预算搜索区分面板事实和可返回字段，立即反映未保存的字段名", () => {
  const draft = scene("buy-request-editor");
  const budget = terms => searchTerms(terms, "预算").map(t => [t.source, t.path]);
  const expected = [["state", "current_state[0].data.pricing.expected_total_price_cents"], ["output", "pricing.expected_total_price_cents"]];
  let terms = sceneTerms(draft, resources);
  for (const entry of expected) assert.ok(budget(terms).some(pair => pair.join() === entry.join()));
  assert.match(terms.find(t => t.path === expected[1][1]).description, /人民币分/);
  draft.contracts.output = schemaDraft(draft.config.output);
  draft.editedContracts.add("output");
  const pricing = draft.contracts.output.fields.find(f => f.name === "pricing");
  pricing.node.fields.find(f => f.name === "expected_total_price_cents").name = "budget_cents";
  pricing.node.fields.push({name:"", required:false, node:schemaDraft({type:"string"})});
  terms = sceneTerms(draft, resources);
  assert.ok(terms.some(t => t.path === "pricing.budget_cents"));
  assert.ok(!terms.some(t => t.path === expected[1][1]));
  assert.ok(terms.some(t => t.path === expected[0][1]));
  assert.match(terms.find(t => t.path === "pricing.basis[0]").format, /hourly_rate_cents/);
});

test("消息角色与交易方身份分别可查，各场景只显示自己的状态", () => {
  const negotiation = sceneTerms(scene("booking-negotiation"), resources);
  const roles = searchTerms(negotiation, "ROLE").filter(t => t.path === "role");
  assert.deepEqual(roles.map(t => t.source).sort(), ["message", "state"]);
  assert.ok(roles.every(t => t.title && t.description));
  assert.ok(!negotiation.some(t => t.path.includes("current_state") || t.path === "tool_call_id"));
  const valuation = sceneTerms(scene("hourly-valuation"), resources);
  assert.ok(valuation.some(t => t.source === "input" && t.path === "tags"));
  assert.ok(!valuation.some(t => t.source === "state" || t.source === "history"));
});

test("工具参数与返回样例、Skill 说明和可选 ID 跟随当前草稿", () => {
  const draft = scene("platform-support");
  const name = "get_self_profile";
  const params = {type:"object", properties:{}, additionalProperties:false};
  const files = {...resources, tools:[{name, proposed:false, draft:{parameters:params, description:"公开资料",
    samples:[{name:"已上架", args:"{}", result:'{"tags":["摄影"]}'}]}}],
    skillTool:{name:"read_skill", description:"读取正文", parameters:{type:"object", required:["id"], properties:{id:{type:"string", enum:[]}}}},
    skills:[{id:"draft-guide", description:"未保存的指引说明"}]};
  draft.config.skills = ["draft-guide"];
  let terms = sceneTerms(draft, files);
  const tool = terms.find(t => t.path === name);
  assert.deepEqual(tool.parameters, params);
  assert.deepEqual(tool.samples, [{name:"已上架", args:"{}", text:'{"tags":["摄影"]}'}]);
  assert.deepEqual(terms.find(t => t.path === "read_skill").parameters.properties.id.enum, ["draft-guide"]);
  assert.deepEqual(files.skillTool.parameters.properties.id.enum, []);
  assert.equal(searchTerms(terms, "未保存的指引")[0].path, "draft-guide");
  draft.config.tools = [];
  draft.config.skills = [];
  terms = sceneTerms(draft, files);
  assert.ok(!terms.some(t => t.source === "tool" || t.source === "skill" || t.path === "tool_calls"));
});
