import {element as el, button, field, input, area, select, checkbox, section, parseJSON, printJSON, cloneJSON} from "./ui.js";
import {contractEditor, schemaDraft, schemaValue} from "./contracts.js";
import {sceneTerms, termReference} from "./terms.js";

const scalarTypes = [["string","文本"], ["integer","整数"], ["number","数值"], ["boolean","布尔"]];
const newConfig = () => ({system_prompt: "system.md", input: {type: "string"}, output: {type: "string"}});
const stack = (...items) => el("div", {class: "stack"}, ...items);
const hint = text => el("p", {class: "hint"}, text);

export function makeDraft(kind, resource) {
  const id = resource?.id || resource?.name || "";
  const draft = {kind, origin: resource ? id : null, revision: resource?.revision || "",
    base: resource, id, dirty: new Set(), tab: "prompt"};
  if (kind === "scene") {
    draft.config = cloneJSON(resource?.config || newConfig());
    draft.contracts = {};
    draft.editedContracts = new Set();
    draft.params = draft.config.model_params == null ? "" : printJSON(draft.config.model_params);
    draft.prompt = resource?.prompt || "";
  } else if (kind === "skill") {
    draft.description = resource?.description || "";
    draft.body = resource?.body || "";
  } else {
    draft.proposed = resource?.proposed ?? true;
    draft.description = resource?.description || "";
    draft.fields = structuredClone(resource?.fields || []);
    draft.parameters = resource?.parameters || {};
    draft.samples = (resource?.samples || []).map(sample => ({
      name: sample.name, args: printJSON(sample.arguments), result: printJSON(sample.result)
    }));
  }
  return draft;
}

export function sceneValue(draft) {
  const config = cloneJSON(draft.config);
  config.id = draft.id;
  for (const key of draft.editedContracts) config[key] = schemaValue(draft.contracts[key], key);
  if (draft.paramsEdited) {
    if (draft.params.trim()) config.model_params = parseJSON(draft.params, "模型参数", true);
    else delete config.model_params;
  }
  return {id: draft.id, config, prompt: draft.prompt};
}

export function skillValue(draft) {
  return {id: draft.id, description: draft.description, body: draft.body};
}

export function toolValue(draft) {
  const samples = draft.samples.map((sample, i) => {
    const label = sample.name || "第 " + (i + 1) + " 条样例";
    return {name: sample.name, arguments: parseJSON(sample.args, label + "的参数", true),
      result: parseJSON(sample.result, label + "的返回值")};
  });
  if (!draft.proposed) return {samples};
  return {name: draft.id, description: draft.description, fields: draft.fields, samples};
}

function mark(d, ui, key, value, part) {
  d[key] = value;
  ui.changed(part);
}

function sceneOptions(label, available, d, key, ui) {
  const current = d.config[key] || [];
  const ids = [...new Set([...available, ...current])];
  const options = el("div", {class: "options"});
  for (const id of ids) {
    options.append(checkbox(id, current.includes(id), enabled => {
      const selected = d.config[key] || [];
      d.config[key] = enabled ? [...selected, id] : selected.filter(key => key !== id);
      ui.changed("settings");
    }));
  }
  if (!ids.length) options.append(hint("暂无可选项"));
  return el("div", {class: "field"}, el("span", {class: "field-label"}, label), options);
}

function settingLimits(d, ui, key, title) {
  return field(title, input(d.config.limits?.[key] ?? "", value => {
    const limits = {...d.config.limits};
    if (value) limits[key] = Number(value); else delete limits[key];
    if (Object.keys(limits).length) d.config.limits = limits; else delete d.config.limits;
    ui.changed("settings");
  }, {type: "number", min: 1, max: 50, step: 1, placeholder: "使用项目默认值"}));
}

function sceneSettings(d, ui) {
  const config = d.config;
  const contracts = [["input","输入"], ["output","输出"]].map(([key, title]) => {
    d.contracts[key] ||= schemaDraft(config[key] || {type:"string"});
    return section(title + "契约", contractEditor(title + "格式", d.contracts[key], () => {
      d.editedContracts.add(key); ui.changed("settings");
    }));
  });
  const model = input(config.model || "", value => {
    if (value) config.model = value; else delete config.model;
    ui.changed("settings");
  }, {placeholder: "使用服务端默认模型"});
  const params = area(d.params, value => {
    d.paramsEdited = true;
    mark(d, ui, "params", value, "settings");
  }, {class: "code-input", spellcheck: "false", placeholder: "{}"});
  return stack(
    checkbox("每次独立运行", config.single_turn === true, enabled => {
      config.single_turn = enabled;
      ui.changed("settings");
    }),
    ...contracts,
    sceneOptions("启用 Skill", ui.skillIDs, d, "skills", ui),
    sceneOptions("启用已实现工具", ui.tools.filter(tool => !tool.proposed).map(tool => tool.name), d, "tools", ui),
    section("高级设置", stack(field("模型", model), field("模型参数（JSON）", params),
      el("div", {class: "two-cols"}, settingLimits(d, ui, "max_llm_calls", "最多模型调用"),
        settingLimits(d, ui, "max_tool_calls", "最多工具调用")))));
}

function drawScene(d, ui, root) {
  const tabs = el("div", {class: "editor-tabs", "aria-label": "Agent 编辑内容"});
  for (const [value, title] of [["prompt","提示词"],["settings","Agent 设置"]]) {
    const tab = button(title, () => { d.tab = value; ui.redraw(); });
    tab.setAttribute("aria-pressed", String(d.tab === value));
    tabs.append(tab);
  }
  root.append(tabs, d.tab === "prompt"
    ? el("div", {class:"prompt-workspace"},
        field("Agent 提示词", area(d.prompt, value => mark(d, ui, "prompt", value, "prompt"),
          {class: "prompt-input", placeholder: "描述这个 Agent 的角色、任务和回答要求"})),
        termReference(sceneTerms(d, ui.reference)))
    : sceneSettings(d, ui));
  const action = d.origin == null ? "创建 Agent" : d.tab === "prompt" ? "保存提示词" : "保存设置";
  root.append(actions(d, ui, action, d.tab));
}

function actions(d, ui, label, part) {
  const row = el("div", {class: "row-actions actions-bar"});
  if (d.origin != null && (d.kind !== "tool" || d.proposed)) {
    row.append(button("删除", ui.remove, "danger"));
  }
  const discard = button("放弃草稿", ui.discard, "quiet");
  discard.id = "discard-draft";
  discard.hidden = !d.dirty.size && d.origin != null;
  row.append(discard);
  row.append(button(label, () => ui.save(part), "primary"));
  return row;
}

function drawSkill(d, ui, root) {
  const used = d.base?.used_by || [];
  root.append(stack(
    field("说明", area(d.description, value => mark(d, ui, "description", value, "skill"),
      {rows: 2, placeholder: "帮助模型判断何时读取这个 Skill"})),
    field("正文（Markdown）", area(d.body, value => mark(d, ui, "body", value, "skill"),
      {class: "prompt-input", placeholder: "写下模型读取这个 Skill 时获得的规则或步骤"})),
    hint(used.length ? "引用它的 Agent　" + used.join("、") : "当前没有已保存的 Agent 引用这个 Skill。")
  ), actions(d, ui, d.origin == null ? "创建 Skill" : "保存 Skill", "skill"));
}

function toolFields(d, ui, refreshSamples) {
  const add = () => {
    d.fields.push({name: "", type: "string", description: "", required: true});
    ui.changed("tool");
    ui.redraw();
  };
  const rows = stack(el("div", {class: "section-heading"}, el("h3", {}, "入参字段"),
    button("添加字段", add, "small")));
  if (!d.fields.length) rows.append(hint("这个工具无需参数。"));
  d.fields.forEach((item, i) => {
    const update = (key, value) => { item[key] = value; ui.changed("tool"); };
    rows.append(el("div", {class: "edit-card"},
      el("div", {class: "two-cols"},
        field("字段名", input(item.name, value => update("name", value), {spellcheck: "false", placeholder: "booking_id", onchange:refreshSamples})),
        field("类型", select(scalarTypes, item.type, value => { update("type", value); refreshSamples(); }))),
      field("字段说明", input(item.description, value => update("description", value))),
      el("div", {class: "section-heading"}, checkbox("必填", item.required, value => { update("required", value); refreshSamples(); }),
        button("移除字段", () => { d.fields.splice(i, 1); ui.changed("tool"); ui.redraw(); }, "small quiet"))));
  });
  return rows;
}

function parameterFields(d) {
  if (d.proposed) return d.fields.filter(item => item.name.trim());
  const params = d.parameters;
  if (params.type !== "object") return null;
  return Object.entries(params.properties || {}).map(([name, schema]) =>
    ({name, type: schema.type, required: (params.required || []).includes(name), description: schema.description}));
}

function sampleArguments(d, sample, ui) {
  const fields = parameterFields(d);
  let values;
  try { values = parseJSON(sample.args, "调用参数", true); } catch { values = null; }
  const simple = fields && values &&
    fields.every(item => scalarTypes.some(([name]) => name === item.type)) &&
    Object.entries(values).every(([key, value]) => fields.some(item => item.name === key) &&
      (typeof value !== "object" || JSON.isRawJSON?.(value)));
  if (!simple || sample.raw) {
    const result = stack(field("调用参数（JSON 对象）",
      area(sample.args, value => { sample.args = value; ui.changed("tool"); }, {class: "code-input", spellcheck: "false", rows: 3})));
    if (fields) result.append(button("按字段填写参数", () => {
      let obj;
      try { obj = parseJSON(sample.args, "调用参数", true); } catch (error) { ui.error(error.message); return; }
      if (Object.keys(obj).some(name => !fields.some(item => item.name === name))) {
        ui.error("参数里有字段表未定义的名称，请先核对。"); return;
      }
      sample.raw = false; ui.redraw();
    }, "small quiet"));
    return result;
  }
  if (!fields.length) return hint("调用参数　{}（无参）");
  const result = el("div", {class: "stack"});
  const controls = el("div", {class: "two-cols"});
  for (const item of fields) {
    const change = raw => {
      if (raw === "" && (!item.required || item.type !== "string")) {
        delete values[item.name];
      } else {
        let value = raw;
        if (item.type === "boolean") value = raw === "true";
        if (item.type === "integer" || item.type === "number") {
          try { value = parseJSON(raw, "数值"); } catch (error) { ui.error(error.message); return; }
        }
        Object.defineProperty(values, item.name, {value, writable: true, enumerable: true, configurable: true});
      }
      sample.args = printJSON(values);
      ui.changed("tool");
    };
    const stored = values[item.name];
    const value = Object.hasOwn(values, item.name) ? (JSON.isRawJSON?.(stored) ? JSON.stringify(stored) : String(stored)) : "";
    const attrs = {placeholder: item.description || (item.required ? "必填" : "可选")};
    if (item.type === "number" || item.type === "integer") {
      attrs.type = "number"; attrs.step = item.type === "integer" ? 1 : "any";
    }
    const control = item.type === "boolean"
      ? select([["","未设置"],["true","是（true）"],["false","否（false）"]], value, change)
      : input(value, change, attrs);
    controls.append(field(item.name + (item.required ? " *" : ""), control));
  }
  result.append(el("div", {class:"section-heading"}, el("span", {class:"field-label"}, "调用参数"),
    button("编辑 JSON", () => { sample.raw = true; ui.redraw(); }, "small quiet")), controls);
  return result;
}

function toolSamples(d, ui) {
  const add = () => {
    d.samples.push({name: "", args: "{}", result: "{}"});
    ui.changed("tool"); ui.redraw();
  };
  const rows = stack(el("div", {class: "section-heading"}, el("h3", {}, "工具样例"),
    button("添加样例", add, "small")));
  if (!d.samples.length) rows.append(hint("暂无已配置的样例。"));
  d.samples.forEach((sample, i) => {
    rows.append(el("div", {class: "edit-card"},
      field("样例名称", input(sample.name, value => { sample.name = value; ui.changed("tool"); },
        {placeholder: "为这条返回结果起个名字"})),
      sampleArguments(d, sample, ui),
      field("返回值（JSON）", area(sample.result, value => { sample.result = value; ui.changed("tool"); },
        {class: "code-input", spellcheck: "false", rows: 4})),
      el("div", {class: "row-actions"}, button("移除样例", () => {
        d.samples.splice(i, 1); ui.changed("tool"); ui.redraw();
      }, "small quiet"))));
  });
  return rows;
}

export function drawEditor(root, d, ui) {
  root.replaceChildren();
  const kind = {scene:"Agent",skill:"Skill",tool:d.proposed ? "提案工具" : "已实现工具"}[d.kind];
  const note = el("span", {class: "dirty-note", id: "dirty-note"}, d.dirty.size ? "未保存草稿" : "");
  const heading = el("div", {class: "editor-heading"},
    el("div", {class: "kind-line"}, kind, el("a", {class:"mobile-chat",href:"#chat"}, "试聊"), note),
    el("h1", {id:"editor-title"}, d.origin == null ? "新建 " + kind : d.origin));
  root.append(heading);
  if (d.origin == null || (d.kind === "tool" && d.proposed)) {
    const idField = field(d.kind === "tool" ? "工具名称" : kind + " ID",
      input(d.id, value => mark(d, ui, "id", value, d.kind === "scene" ? "settings" : d.kind),
        {spellcheck: "false", autocomplete:"off", placeholder: d.kind === "tool" ? "get_refund_status" : "小写英文、数字和连字符"}));
    idField.classList.add("id-field");
    root.append(idField);
  }
  if (d.kind === "scene") drawScene(d, ui, root);
  if (d.kind === "skill") drawSkill(d, ui, root);
  if (d.kind === "tool") {
    const samples = el("div");
    const refreshSamples = () => samples.replaceChildren(toolSamples(d, ui));
    refreshSamples();
    const body = d.proposed
      ? stack(field("工具描述", area(d.description, value => mark(d, ui, "description", value, "tool"),
          {rows: 2, placeholder: "说明工具能查询什么、适合何时调用"})), toolFields(d, ui, refreshSamples))
      : stack(el("p", {}, d.description), section("已实现的入参 Schema", el("pre", {}, printJSON(d.parameters))));
    root.append(stack(body, samples),
      actions(d, ui, d.proposed ? (d.origin == null ? "创建提案工具" : "保存提案工具") : "保存样例", "tool"));
  }
}
