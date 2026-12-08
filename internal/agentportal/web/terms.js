import {schemaDraft} from "./contracts.js";
import {button, element as el, input, printJSON, section} from "./ui.js";

const labels = {
  state:"可读状态", output:"可返回的字段", input:"场景输入", tool:"可用工具", skill:"可用 Skill",
  history:"业务历史", message:"消息协议"
};
const types = {string:"文本", object:"对象", array:"列表", integer:"整数", number:"数值", boolean:"布尔值"};

function enumText(values) {
  return values.map(value => value || '""').join("、");
}

function contractTerms(draft, side) {
  const root = draft.editedContracts.has(side) ? draft.contracts[side] : schemaDraft(draft.config[side] || {type:"string"});
  const terms = [];
  function visit(node, path, required) {
    const {type, title, description, enum: values} = node.settings;
    terms.push({source:side, path, title:title || (path ? "" : labels[side]), description,
      format:[types[type], required && "必填", values?.length && "可选值 " + enumText(values)].filter(Boolean).join(" · ")});
    if (type === "object") {
      for (const field of node.fields) {
        if (field.name) visit(field.node, path ? path + "." + field.name : field.name, field.required);
      }
    } else if (type === "array" && node.item) {
      visit(node.item, path + "[0]", false);
    }
  }
  visit(root, "", false);
  return terms;
}

function toolTerm(tool) {
  const d = tool.draft;
  const samples = d ? d.samples.map(sample => ({name:sample.name, args:sample.args, text:sample.result})) :
    (tool.samples || []).map(sample => ({name:sample.name, args:printJSON(sample.arguments), text:printJSON(sample.result)}));
  const parameters = d?.parameters || tool.parameters;
  return {source:"tool", path:tool.name, title:"", description:d?.description ?? tool.description, parameters, samples};
}

export function sceneTerms(draft, {groups, tools, skills, skillTool}) {
  const ids = draft.config.skills || [];
  const enabled = draft.config.tools || [];
  const terms = [];
  for (const group of groups) {
    if (group.scenes && !group.scenes.includes(draft.id)) continue;
    if (group.source === "tool_message" && !ids.length && !enabled.length) continue;
    const source = group.source === "tool_message" ? "message" : group.source;
    for (const term of group.terms) terms.push({...term, source});
  }
  terms.push(...contractTerms(draft, "input"), ...contractTerms(draft, "output"));
  for (const tool of tools) {
    if (!tool.proposed && enabled.includes(tool.name)) terms.push(toolTerm(tool));
  }
  if (ids.length && skillTool) {
    const parameters = structuredClone(skillTool.parameters);
    parameters.properties.id.enum = ids;
    terms.push(toolTerm({...skillTool, parameters}));
  }
  for (const skill of skills) {
    if (ids.includes(skill.id)) terms.push({source:"skill", path:skill.id, title:"", description:skill.description});
  }
  return terms;
}

export function searchTerms(terms, query) {
  const words = query.trim().toLowerCase().split(/\s+/);
  return terms.filter(term => {
    const text = [labels[term.source], term.path, term.title, term.description, term.format,
      term.parameters && JSON.stringify(term.parameters)].filter(Boolean).join(" ").toLowerCase();
    return words.every(word => text.includes(word));
  });
}

function termRow(term, status) {
  const row = el("div", {class:"term"});
  if (term.title) row.append(el("strong", {}, term.title));
  if (term.path) {
    const code = el("code", {}, term.path);
    const copy = button("复制", async () => {
      try {
        await navigator.clipboard.writeText(term.path);
        status.textContent = "已复制 " + term.path;
      } catch {
        const range = document.createRange();
        range.selectNodeContents(code);
        const selection = window.getSelection();
        selection.removeAllRanges();
        selection.addRange(range);
        status.textContent = "路径已选中，可用复制快捷键。";
      }
    }, "small quiet");
    copy.setAttribute("aria-label", "复制 " + term.path);
    row.append(code, copy);
  }
  if (term.description) row.append(el("p", {}, term.description));
  if (term.format) row.append(el("small", {}, term.format));
  if (term.parameters) {
    const args = Object.entries(term.parameters.properties || {});
    if (args.length) {
      const list = el("div", {class:"tool-arguments"});
      for (const [name, schema] of args) {
        const required = term.parameters.required?.includes(name) ? "必填" : "选填";
        const arg = el("div", {}, schema.title && el("strong", {}, schema.title),
          el("p", {}, el("code", {}, name), " · " + (types[schema.type] || schema.type) + " · " + required));
        if (schema.description) arg.append(el("p", {}, schema.description));
        if (schema.enum?.length) arg.append(el("small", {}, "可选值　" + enumText(schema.enum)));
        if (schema.items?.enum?.length) arg.append(el("small", {}, "列表项可选值　" + enumText(schema.items.enum)));
        list.append(arg);
      }
      list.append(section("完整参数定义", el("pre", {}, printJSON(term.parameters))));
      row.append(section("调用参数", list));
    } else {
      row.append(el("small", {}, "调用参数　{}（无参）"));
    }
    for (const sample of term.samples) {
      row.append(section("返回样例 · " + sample.name, el("div", {},
        el("small", {}, "调用参数"), el("pre", {}, sample.args),
        el("small", {}, "返回值"), el("pre", {}, sample.text))));
    }
  }
  return row;
}

export function termReference(terms) {
  const result = el("div", {class:"term-groups"});
  const status = el("p", {class:"term-status", role:"status"});
  function show(query) {
    const found = searchTerms(terms, query);
    status.textContent = "";
    result.replaceChildren();
    for (const [source, label] of Object.entries(labels)) {
      const rows = found.filter(term => term.source === source);
      if (!rows.length) continue;
      result.append(section(label, el("div", {}, ...rows.map(term => termRow(term, status))), !!query.trim()));
    }
    if (!found.length) result.append(el("p", {class:"hint"}, "没有匹配的术语"));
  }
  show("");
  return el("aside", {class:"term-reference", "aria-label":"本场景术语"},
    el("h3", {}, "本场景术语"),
    input("", show, {type:"search", "aria-label":"搜索本场景术语", placeholder:"搜索中文或字段名"}),
    status, result);
}
