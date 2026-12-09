import {api, button, canonicalJSON, element as el} from "./ui.js";
import {drawEditor, makeDraft, sceneValue, skillValue, toolValue} from "./editors.js";
import {createTrial} from "./trial.js";

const byID = id => document.getElementById(id);
const groups = [
  {kind:"scene", title:"Agent", collection:"scenes", add:"新建 Agent"},
  {kind:"skill", title:"Skill", collection:"skills", add:"新建 Skill"},
  {kind:"tool", title:"工具", collection:"tools", add:"新建提案工具"}
];
const drafts = new Map();
let workspace = {scenes:[],skills:[],tools:[]};
let selected = "";
let busy = false;

function notify(message, error = false) {
  const notice = byID("notice");
  notice.textContent = message;
  notice.classList.toggle("error", error);
  notice.hidden = !message;
}

function keyOf(kind, id) { return kind + "/" + (id ?? ""); }
function nameOf(record) { return record?.id ?? record?.name; }
function records(kind) { return workspace[groups.find(group => group.kind === kind).collection]; }
function stored(kind, id) { return records(kind).find(value => nameOf(value) === id); }

function draftFor(kind, id) {
  const key = keyOf(kind, id);
  if (!drafts.has(key)) {
    const source = stored(kind, id);
    if (!source && id != null) return null;
    drafts.set(key, makeDraft(kind, source));
  }
  return drafts.get(key);
}

function list(kind) {
  const items = records(kind).map(value => ({key: keyOf(kind, nameOf(value)), id: nameOf(value), value}));
  const keys = new Set(items.map(item => item.key));
  for (const [key, draft] of drafts) {
    if (draft.kind === kind && !keys.has(key)) items.push({key, id: draft.origin, value: draft.base});
  }
  return items;
}

function label(item) {
  const draft = drafts.get(item.key);
  if (draft?.origin == null && draft) return draft.id || "未命名草稿";
  return item.id;
}

function sceneForKey(key) {
  if (drafts.has(key)) return drafts.get(key);
  const item = list("scene").find(item => item.key === key);
  return item && draftFor("scene", item.id);
}

function trialTools() {
  return list("tool").flatMap(item => {
    const draft = drafts.get(item.key);
    if (draft && (draft.origin == null || draft.dirty.size)) {
      if (!draft.id.trim()) return [];
      return [{key:item.key, name:draft.id, proposed:draft.proposed, draft}];
    }
    return [{...item.value, key:item.key}];
  });
}

function applyWorkspace(data) {
  workspace = {...data, scenes:data.scenes || [],skills:data.skills || [],tools:data.tools || []};
  for (const [key, draft] of drafts) {
    if (draft.origin == null) continue;
    const fresh = stored(draft.kind, draft.origin);
    if (draft.dirty.size) {
      if (fresh && draft.kind === "skill") draft.base.used_by = fresh.used_by;
      continue;
    }
    if (fresh) {
      const replacement = makeDraft(draft.kind, fresh);
      replacement.tab = draft.tab;
      drafts.set(key, replacement);
    } else drafts.delete(key);
  }
}

const trial = createTrial({
  sceneOptions: () => list("scene").map(item => [item.key, label(item)]),
  scene: sceneForKey, tools: trialTools,
  cases: () => workspace.cases || [],
  inputExamples: id => workspace.input_examples?.[id] || [],
  skillDrafts: () => [...drafts.values()].filter(draft => draft.kind === "skill"), notify
});

function drawer(open) {
  document.body.classList.toggle("library-open", open);
  byID("scrim").hidden = !open;
  byID("library-toggle").setAttribute("aria-expanded", String(open));
}

function openResource(kind, id) {
  const d = draftFor(kind, id);
  if (!d) return;
  selected = keyOf(kind, id);
  drawer(false);
  draw();
  if (kind === "scene") trial.choose(selected);
}

function drawLibrary() {
  const nav = byID("resources");
  nav.replaceChildren();
  for (const group of groups) {
    const block = el("div", {class:"nav-group"});
    const add = button("＋", () => openResource(group.kind, null), "nav-add");
    add.setAttribute("aria-label", group.add);
    add.title = group.add;
    block.append(el("div", {class:"nav-heading"}, el("h3", {}, group.title), add));
    const entries = list(group.kind);
    if (!entries.length) block.append(el("p", {class:"nav-empty"}, "暂无" + group.title));
    for (const item of entries) {
      const draft = drafts.get(item.key);
      const action = button("", () => openResource(group.kind, item.id), "nav-item");
      action.setAttribute("aria-current", String(item.key === selected));
      action.append(el("span", {class:"nav-name"}, label(item)));
      if (group.kind === "tool" && (draft?.proposed ?? item.value?.proposed)) {
        action.append(el("span", {class:"nav-kind"}, "提案"));
      }
      if (draft?.dirty.size) action.append(el("span", {class:"draft-mark"}, "草稿"));
      block.append(action);
    }
    nav.append(block);
  }
}

function setInitialSelection() {
  if (selected && drafts.has(selected)) return;
  const first = workspace.scenes[0];
  const id = first?.id ?? null;
  draftFor("scene", id);
  selected = keyOf("scene", id);
}

function draw() {
  setInitialSelection();
  drawLibrary();
  const d = drafts.get(selected);
  const skillIDs = list("skill").map(item => drafts.get(item.key)?.id || item.id).filter(Boolean);
  drawEditor(byID("editor"), d, {
    tools:workspace.tools, skillIDs, redraw:draw,
    reference:{groups:workspace.terms || [], tools:trialTools(), skillTool:workspace.skill_tool,
      skills:list("skill").map(item => drafts.get(item.key) || item.value)},
    changed(part) {
      d.dirty.add(part);
      drawLibrary();
      const note = byID("dirty-note");
      if (note) note.textContent = "未保存草稿";
      const discard = byID("discard-draft");
      if (discard) discard.hidden = false;
      if (d.kind === "tool" || (d.kind === "scene" && part === "settings")) trial.update();
    },
    error: message => notify(message, true),
    save: part => save(d, part), remove: () => remove(d), discard: () => discard(d)
  });
  byID("editor").setAttribute("aria-busy", "false");
  trial.update();
}

async function withWorkspace(action) {
  if (busy) return;
  busy = true;
  byID("workspace").inert = true;
  byID("refresh").disabled = true;
  try {
    await action();
  } catch (error) {
    const message = error.status === 409 ? error.message + " 当前草稿已保留。" : error.message;
    notify(message, true);
  } finally {
    busy = false;
    byID("workspace").inert = false;
    byID("refresh").disabled = false;
  }
}

function resourcePath(d) {
  const segment = d.kind === "scene" ? "scenes" : d.kind === "skill" ? "skills" :
    d.proposed ? "proposed-tools" : "tools";
  return "/api/" + segment + (d.origin == null ? "" : "/" + encodeURIComponent(d.origin));
}

function save(d, part) {
  return withWorkspace(async () => {
    const create = d.origin == null;
    let path = resourcePath(d);
    let body;
    if (d.kind === "scene") {
      if (create) body = sceneValue(d);
      else if (part === "prompt") {
        path += "/prompt"; body = {prompt:d.prompt};
      } else {
        path += "/settings"; body = {config:sceneValue(d).config};
      }
    } else if (d.kind === "skill") body = skillValue(d);
    else {
      body = toolValue(d);
      if (!d.proposed) path += "/fixtures";
    }
    if (!create) body.revision = d.revision;
    await api(path, create ? "POST" : "PUT", body);
    const updated = await api("/api/workspace");
    drafts.delete(keyOf(d.kind, d.origin));
    applyWorkspace(updated);
    const next = draftFor(d.kind, d.id);
    if (!next) throw new Error("已保存，请刷新工作区以便重新读取资源。");

    let concurrent = false;
    if (!create && d.kind === "scene") {
      if (part === "prompt" && d.dirty.has("settings")) {
        concurrent = canonicalJSON(d.base.config) !== canonicalJSON(next.base.config);
        next.config = d.config;
        next.contracts = d.contracts;
        next.editedContracts = d.editedContracts;
        next.params = d.params;
        next.paramsEdited = d.paramsEdited;
        next.dirty.add("settings");
        next.tab = d.tab;
      }
      if (part === "settings" && d.dirty.has("prompt")) {
        concurrent = d.base.prompt !== next.base.prompt;
        next.prompt = d.prompt;
        next.dirty.add("prompt");
      }
      next.tab = d.tab;
      if (concurrent) next.revision = d.revision;
    }
    selected = keyOf(d.kind, d.id);
    if (d.origin !== d.id) trial.rekey(d.kind, keyOf(d.kind, d.origin), selected);
    draw();
    if (d.kind === "scene") trial.choose(selected);
    if (concurrent) notify("本次修改已保存，另一份草稿对应的磁盘文件同时发生了变化。草稿已保留，请核对后重新读取。", true);
    else notify(next.dirty.size ? "已保存本项修改，另一项仍为本页草稿。" : "已保存到项目。");
  });
}

function discard(d) {
  return withWorkspace(async () => {
    if (d.dirty.size && !window.confirm("放弃这项资源的未保存修改，并重新读取项目版本？")) return;
    const data = await api("/api/workspace");
    if (d.origin == null) trial.rekey(d.kind, keyOf(d.kind, null));
    drafts.delete(keyOf(d.kind, d.origin));
    applyWorkspace(data);
    if (d.origin != null && stored(d.kind, d.origin)) draftFor(d.kind, d.origin);
    draw();
    notify("已重新读取项目。");
  });
}

function remove(d) {
  return withWorkspace(async () => {
    const referenced = d.kind === "skill" ? d.base?.used_by || [] : [];
    const suffix = referenced.length ? "\n已有 Agent 引用它：" + referenced.join("、") : "";
    if (!window.confirm("从项目删除「" + d.origin + "」？" + suffix)) return;
    await api(resourcePath(d), "DELETE", {revision:d.revision});
    trial.rekey(d.kind, keyOf(d.kind, d.origin));
    drafts.delete(keyOf(d.kind, d.origin));
    applyWorkspace(await api("/api/workspace"));
    draw();
    notify("已从项目删除。");
  });
}

function refresh(initial = false) {
  return withWorkspace(async () => {
    applyWorkspace(await api("/api/workspace"));
    const changed = [...drafts.values()].some(d => d.origin != null && d.dirty.size &&
      stored(d.kind, d.origin)?.revision !== d.revision);
    draw();
    if (changed) notify("项目文件已变化。未保存的草稿仍在页面中，放弃草稿可读取磁盘版本。", true);
    else if (!initial) notify("已刷新项目，未保存的草稿已保留。");
  });
}

byID("refresh").addEventListener("click", () => refresh());
byID("library-toggle").addEventListener("click", () => drawer(!document.body.classList.contains("library-open")));
byID("scrim").addEventListener("click", () => drawer(false));
document.addEventListener("keydown", event => { if (event.key === "Escape") drawer(false); });
window.addEventListener("beforeunload", event => {
  if ([...drafts.values()].some(d => d.dirty.size)) { event.preventDefault(); event.returnValue = ""; }
});
refresh(true);
