import {area, button, checkbox, cloneJSON, element as el, field, input, parseJSON, section, select} from "./ui.js";

const types = [["string","文本"], ["object","对象"], ["array","列表"], ["integer","整数"], ["number","数值"], ["boolean","布尔"]];
const stack = (...children) => el("div", {class:"stack"}, ...children);
const signed = name => name === "minimum" || name === "maximum";
const limits = {
  string: [["minLength","最短字数"], ["maxLength","最长字数"]],
  integer: [["minimum","最小值"], ["maximum","最大值"]],
  number: [["minimum","最小值"], ["maximum","最大值"]],
  array: [["minItems","最少项数"], ["maxItems","最多项数"]]
};

export function schemaDraft(schema) {
  const {properties, required, items, ...settings} = cloneJSON(schema);
  return {
    settings, bounds: {},
    fields: Object.entries(properties || {}).map(([name, value]) => ({
      name, required: (required || []).includes(name), node: schemaDraft(value)
    })),
    item: items ? schemaDraft(items) : null
  };
}

export function schemaValue(node) {
  const value = {...node.settings};
  for (const [key, label] of limits[value.type] || []) {
    if (!Object.hasOwn(node.bounds, key)) continue;
    const raw = node.bounds[key];
    if (!raw.trim()) delete value[key];
    else value[key] = parseJSON(raw, label);
  }
  if (value.type === "array") value.items = schemaValue(node.item);
  if (value.type === "object") {
    value.properties = Object.create(null);
    const required = [];
    for (const entry of node.fields) {
      if (!entry.name || Object.hasOwn(value.properties, entry.name)) {
        throw new Error("请填写唯一的契约字段名。");
      }
      value.properties[entry.name] = schemaValue(entry.node);
      if (entry.required) required.push(entry.name);
    }
    if (required.length) value.required = required;
  }
  return value;
}

export function contractEditor(label, root, changed) {
  const container = stack();
  function update() {
    container.replaceChildren(draw(root, label, true));
  }
  function draw(node, title, top = false) {
    const settings = node.settings;
    const options = top ? types.slice(0, 2) : types;
    const choose = select(options, settings.type, type => {
      node.settings = {type};
      node.bounds = {};
      if (settings.description) node.settings.description = settings.description;
      node.fields = [];
      node.item = type === "array" ? schemaDraft({type:"string"}) : null;
      if (type === "object") node.settings.additionalProperties = false;
      changed(); update();
    });
    const body = stack(field(title, choose));
    const edit = (key, value) => {
      if (value === "") delete settings[key]; else settings[key] = value;
      changed();
    };
    const more = stack(field("说明", input(settings.description || "", value => edit("description", value))));
    for (const [key, name] of limits[settings.type] || []) {
      const saved = settings[key] == null ? "" : JSON.stringify(settings[key]);
      const control = input(node.bounds[key] ?? saved, value => {
        node.bounds[key] = value; changed();
      }, {inputmode:signed(key) ? "decimal" : "numeric"});
      more.append(field(name, control));
    }
    if (settings.type === "object") {
      for (const entry of node.fields) {
        body.append(el("div", {class:"edit-card"},
          field("字段名", input(entry.name, value => { entry.name = value; changed(); }, {placeholder:"field_name", spellcheck:"false"})),
          draw(entry.node, "字段类型"),
          el("div", {class:"section-heading"},
            checkbox("必填", entry.required, enabled => { entry.required = enabled; changed(); }),
            button("删除字段", () => { node.fields.splice(node.fields.indexOf(entry), 1); changed(); update(); }, "small quiet"))));
      }
      body.append(button("添加字段", () => {
        node.fields.push({name:"", required:true, node:schemaDraft({type:"string"})});
        changed(); update();
      }, "small"));
      more.append(checkbox("允许未声明的字段", settings.additionalProperties !== false, checked => {
        settings.additionalProperties = checked; changed();
      }));
    }
    if (settings.type === "array") body.append(draw(node.item, "列表元素类型"));
    body.append(section("说明与约束", more));
    return body;
  }
  update();
  return container;
}

const integerCeiling = new Intl.NumberFormat("en-US", {
  useGrouping: false, maximumFractionDigits: 0, roundingMode: "ceil"
});

export function numberInputConstraints(schema) {
  const integer = schema.type === "integer";
  let min = schema.minimum == null ? undefined : JSON.stringify(schema.minimum);
  if (integer && min !== undefined) min = integerCeiling.format(min);
  const max = schema.maximum == null ? undefined : JSON.stringify(schema.maximum);
  return {min, max, step: integer ? 1 : "any"};
}

export function inputForm(schema) {
  function build(s, label) {
    const controls = stack();
    let read;
    if (s.description) controls.append(el("p", {class:"hint"}, s.description));
    if (s.type === "object") {
      const members = [];
      for (const [key, child] of Object.entries(s.properties || {})) {
        const required = (s.required || []).includes(key);
        const item = build(child, key);
        let included = required;
        if (!required) {
          item.element.disabled = true;
          controls.append(checkbox("填写 " + key, false, value => {
            included = value; item.element.disabled = !value;
          }));
        }
        members.push({key, item, included: () => included});
        controls.append(item.element);
      }
      const extra = area("{}", () => {}, {rows:2, spellcheck:"false"});
      if (s.additionalProperties !== false) controls.append(field("额外字段（JSON 对象）", extra));
      read = () => {
        const value = s.additionalProperties !== false ? parseJSON(extra.value, "额外字段", true) : Object.create(null);
        for (const {key, item, included} of members) {
          if (Object.hasOwn(value, key)) throw new Error("请在对应字段中填写 " + key);
          if (included()) Object.defineProperty(value, key, {value:item.read(), enumerable:true});
        }
        return value;
      };
    } else if (s.type === "array") {
      const entries = [];
      const list = stack();
      const add = button("添加一项", () => {
        const item = build(s.items, "列表项");
        const row = el("div", {class:"contract-list-row"}, item.element, button("移除", () => {
          entries.splice(entries.indexOf(item), 1); row.remove();
        }, "small quiet"));
        entries.push(item); list.append(row);
        item.element.querySelector("input,select,textarea,button")?.focus();
      }, "small");
      controls.append(list, add);
      read = () => entries.map(item => item.read());
    } else {
      let control;
      if (s.type === "boolean") {
        control = select([["","请选择"],["true","是"],["false","否"]], "", () => {});
        control.required = true;
        read = () => control.value === "true";
      } else if (s.type === "number" || s.type === "integer") {
        control = input("", () => {}, {type:"number", required:true, ...numberInputConstraints(s)});
        read = () => parseJSON(control.value, label);
      } else {
        control = input("", () => {});
        read = () => control.value;
      }
      control.setAttribute("aria-label", label);
      controls.append(control);
    }
    const element = el("fieldset", {class:"contract-field"}, el("legend", {}, label), controls);
    return {element, read};
  }
  return build(schema, "本轮输入");
}
