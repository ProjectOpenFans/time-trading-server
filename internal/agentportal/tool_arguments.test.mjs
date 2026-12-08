import assert from "node:assert/strict";
import test from "node:test";
import {termReference} from "./web/terms.js";

test("调用参数直接显示中文说明、必填标记和列表项可选值", t => {
  const elements = [];
  function element(tag) {
    const node = {
      tag, children:[], append(...items) { this.children.push(...items); },
      replaceChildren(...items) { this.children = items; },
      setAttribute(name, value) { this[name] = value; }, addEventListener() {}
    };
    elements.push(node);
    return node;
  }
  globalThis.document = {createElement:element};
  t.after(() => { delete globalThis.document; });
  termReference([{source:"tool", path:"quote", samples:[], parameters:{type:"object", required:["basis"], properties:{
    basis:{type:"array", title:"计算依据", description:"选择定价字段。", items:{type:"string", enum:["duration_minutes", "hourly_rate_cents"]}},
    id:{type:"string", title:"Skill 标识", enum:["", "guide"]}
  }}}]);
  function text(node) {
    return typeof node === "string" ? node : node.children.map(text).join(" ");
  }
  const [basis, id] = elements.find(node => node.class === "tool-arguments").children;
  assert.match(text(basis), /计算依据.*basis.*列表.*必填.*选择定价字段。.*列表项可选值.*duration_minutes、hourly_rate_cents/);
  assert.match(text(id), /Skill 标识.*id.*文本.*选填.*可选值.*""、guide/);
});
