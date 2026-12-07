import assert from "node:assert/strict";
import test from "node:test";
import {inputForm, numberInputConstraints, schemaDraft, schemaValue} from "./web/contracts.js";
import {makeDraft, sceneValue} from "./web/editors.js";
import {parseJSON} from "./web/ui.js";

test("integer steps start at the first allowed integer", () => {
  for (const [minimum, expected] of [[0.5, "1"], [0.01, "1"], [-1.8, "-1"], [0, "0"], [7, "7"]]) {
    const constraints = numberInputConstraints({type: "integer", minimum, maximum: 9.5});
    assert.deepEqual(constraints, {min: expected, max: "9.5", step: 1});
  }
  assert.equal(numberInputConstraints({type: "integer"}).min, undefined);
});

test("integer bounds preserve JSON precision", {skip: typeof JSON.rawJSON !== "function"}, () => {
  for (const [raw, expected] of [["1.00000000000000000001", "2"], ["9007199254740992.1", "9007199254740993"]]) {
    const minimum = parseJSON(raw, "minimum");
    assert.equal(numberInputConstraints({type: "integer", minimum}).min, expected);
  }
});

test("decimal inputs keep their fractional bounds", () => {
  const constraints = numberInputConstraints({type: "number", minimum: 0.5, maximum: 1.5});
  assert.deepEqual(constraints, {min: "0.5", max: "1.5", step: "any"});
});

test("schema draft and value preserve title and string enum including empty string", () => {
  const draft = schemaDraft({type: "string", title: "重复类型", description: "说明", enum: ["", "weekly"]});
  assert.deepEqual(schemaValue(draft, "output.repeat"), {type: "string", title: "重复类型", description: "说明", enum: ["", "weekly"]});
  delete draft.settings.enum;
  assert.deepEqual(schemaValue(draft, "output.repeat"), {type: "string", title: "重复类型", description: "说明"});
  draft.settings.enum = ["online", "online"];
  assert.throws(() => schemaValue(draft, "output.repeat"), /output\.repeat\.enum.*重复/);
});

test("editing a title preserves invalid enums until the field is explicitly corrected", () => {
  for (const field of [
    {type:"string", enum:"online"}, {type:"string", enum:null}, {type:"string", enum:[]},
    {type:"string", enum:["online", 1]}, {type:"integer", enum:["1"]}
  ]) {
    const schema = {type:"object", properties:{mode:field}};
    const draft = makeDraft("scene", {id:"trial", config:{input:schema}});
    const input = schemaDraft(schema);
    draft.contracts.input = input;
    draft.editedContracts.add("input");
    input.settings.title = "新标题";
    assert.throws(() => sceneValue(draft), /input\.mode\.enum/);
    const mode = input.fields[0].node.settings;
    assert.deepEqual(mode, field);
    if (mode.type === "string") mode.enum = ["online"];
    else delete mode.enum;
    assert.deepEqual(sceneValue(draft).config.input.properties.mode, mode);
  }
});

test("top-level text enums use a titled selector and return the exact chosen string", t => {
  assert.equal(inputForm({type:"string", title:"用户提问"}), null);
  const elements = {};
  globalThis.document = {createElement(tag) {
    const node = {
      children: [], append(...items) { this.children.push(...items); },
      addEventListener() {}, setAttribute(key, value) { this[key] = value; }
    };
    (elements[tag] ??= []).push(node);
    return node;
  }};
  t.after(() => { delete globalThis.document; });
  const form = inputForm({type:"string", title:"交易方式", enum:["online", " offline "]});
  assert.deepEqual(elements.legend[0].children, ["本轮输入 · 交易方式"]);
  assert.deepEqual(elements.option.map(option => option.children[0]), ["请选择", "online", " offline "]);
  const [select] = elements.select;
  assert.equal(select.required, true);
  select.selectedIndex = 0;
  assert.equal(form.read(), undefined);
  select.selectedIndex = 2;
  assert.equal(form.read(), " offline ");
});
