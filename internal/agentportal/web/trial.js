import {api, canonicalJSON, checkbox, element as el, field, parseJSON, printJSON, section, select} from "./ui.js";
import {sceneValue, skillValue, toolValue} from "./editors.js";
import {inputForm} from "./contracts.js";

const byID = id => document.getElementById(id);
const eventNames = {
  model: "模型调用", llm: "模型调用", tool: "工具调用", tool_call: "工具调用",
  skill: "读取 Skill", skill_load: "读取 Skill", skill_reload: "重读 Skill", skill_reuse: "复用 Skill"
};

function previewSamples(tool) {
  if (!tool.draft) return tool.samples || [];
  return tool.draft.samples.flatMap(sample => {
    try {
      return [{name:sample.name, arguments:parseJSON(sample.args, "调用参数", true)}];
    } catch {
      return [];
    }
  });
}

function sampleGroups(samples) {
  const groups = new Map();
  for (const sample of samples) {
    const key = canonicalJSON(sample.arguments);
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(sample);
  }
  return groups;
}

function labelStep(step) {
  const kind = eventNames[step.kind] || step.kind || "执行步骤";
  return kind + (step.name ? " · " + step.name : "");
}

function casePreview(fixed) {
  const content = el("div", {class:"step-data"},
    el("strong", {}, "当前状态快照"), el("pre", {}, printJSON(fixed.snapshot)),
    el("strong", {}, "业务历史（" + fixed.history.length + " 条）"));
  for (const message of fixed.history) {
    let body;
    try {
      body = printJSON(parseJSON(message.content, "消息正文", true));
    } catch {
      body = message.content;
    }
    content.append(el("div", {}, el("small", {}, "消息角色 · " + message.role), el("pre", {}, body)));
  }
  return section("查看起始快照与历史", content);
}

function stepView(steps, duration) {
  if (!steps?.length) return null;
  const labels = steps.slice(0, 3).map(labelStep);
  const more = steps.length > 3 ? " …" : "";
  const timing = typeof duration === "number" ? " · " + duration + " ms" : "";
  const singleTiming = steps.length === 1 ? timing : "";
  const items = steps.map(step => {
    const failed = step.error || step.status === "error";
    const label = labelStep(step) + (step.sample ? " · " + step.sample : "") + (failed ? " · 失败" : "");
    const content = el("div", {class:"step-data"});
    const metadata = [];
    if (typeof step.duration_ms === "number") metadata.push("耗时 " + step.duration_ms + " ms");
    const usage = step.response?.usage;
    for (const [key, title] of [["prompt_tokens","输入"],["completion_tokens","输出"]]) {
      const count = usage?.[key];
      if (typeof count === "number" || JSON.isRawJSON?.(count)) metadata.push(title + " " + JSON.stringify(count) + " Token");
    }
    if (step.call_id) metadata.push("调用 ID " + step.call_id);
    if (metadata.length) content.append(el("p", {class:"hint"}, metadata.join(" · ")));
    if (step.error) content.append(el("p", {class:"local-error"}, step.error));
    for (const [key, title] of [["request","模型请求"],["response","模型返回"],["arguments","工具入参"],["result","实际结果"]]) {
      if (Object.hasOwn(step, key)) {
        content.append(el("div", {}, el("strong", {}, title), el("pre", {}, printJSON(step[key]))));
      }
    }
    return section(label + singleTiming, content);
  });
  if (items.length === 1) return items[0];
  return el("details", {class: "surface-details"},
    el("summary", {}, labels.join(" / ") + more + timing), el("div", {class: "step-list"}, ...items));
}

export function createTrial(source) {
  const options = byID("trial-options");
  const casePicker = byID("trial-case");
  const question = byID("question");
  const structured = byID("structured-input");
  const start = byID("start-chat");
  const send = byID("send-chat");
  const stop = byID("stop-chat");
  const history = byID("chat-history");
  const sessions = [];
  const settings = new Map();
  let target = "";
  let active = null;
  let pending = null;
  let starting = false;

  function targetState() {
    if (!settings.has(target)) settings.set(target, {proposals:new Set(), samples:new Map()});
    return settings.get(target);
  }

  function enabledTools(draft) {
    const enabled = new Set(draft.config.tools || []);
    return source.tools().filter(tool => tool.proposed
      ? targetState().proposals.has(tool.key) : enabled.has(tool.name));
  }

  function availableCases(draft) {
    const schema = draft.editedContracts.has("input") ? draft.contracts.input.settings : draft.config.input;
    return schema?.type === "string" ? source.cases().filter(item => item.scene_id === draft.id) : [];
  }

  const messageExample = byID("message-example");
  messageExample.onchange = () => {
    const sample = source.inputExamples(active.scene)[Number(messageExample.value)];
    if (messageExample.value && sample) {
      question.value = sample.input;
      question.focus();
    }
    messageExample.value = "";
  };

  function updateControls() {
    const hasScene = source.sceneOptions().some(([key]) => key === target);
    start.disabled = starting || !!pending || !hasScene;
    start.textContent = starting ? "正在创建…" : active ? "用草稿新开对话" : "用草稿试聊";
    const disabled = !active || starting || !!pending;
    const examples = active && !active.form ? source.inputExamples(active.scene).filter(example => typeof example.input === "string") : [];
    messageExample.hidden = !examples.length;
    messageExample.disabled = disabled;
    if (messageExample.dataset.scene !== active?.scene) {
      messageExample.dataset.scene = active?.scene || "";
      messageExample.replaceChildren(new Option("填入产品对话样例", ""), ...examples.map((example, i) => new Option(example.title, String(i))));
    }
    question.hidden = !!active?.form;
    question.disabled = disabled || question.hidden;
    structured.hidden = !active?.form;
    if (active?.form) {
      if (structured.firstChild !== active.form.element) structured.replaceChildren(active.form.element);
      active.form.element.disabled = disabled;
    } else {
      structured.replaceChildren();
    }
    question.placeholder = active?.fixed?.question || (active ? "给 Agent 发消息…" : "先用草稿开启试聊");
    send.textContent = active?.fixed ? "从样例回合运行" : active?.singleTurn ? "独立运行" : "发送";
    send.disabled = disabled;
    stop.hidden = !pending;
  }

  function focusInput() {
    if (active?.form) structured.querySelector("input:enabled, select:enabled, textarea:enabled, button:enabled")?.focus();
    else question.focus();
  }

  function updateOptions() {
    const scenes = source.sceneOptions();
    if (!scenes.some(([id]) => id === target)) target = scenes[0]?.[0] || "";
    const d = target && source.scene(target);
    byID("trial-target").textContent = d ? d.id || "未命名草稿" : "";
    options.replaceChildren();
    casePicker.replaceChildren();
    casePicker.hidden = true;
    if (!d) {
      options.append(el("p", {class: "hint"}, "新建 Agent 后即可试聊。"));
      updateControls(); return;
    }
    options.append(field("试聊 Agent", select(scenes, target, value => { target = value; updateOptions(); })));
    const proposed = source.tools().filter(tool => tool.proposed);
    const state = targetState();
    const cases = availableCases(d);
    if (cases.length && (state.caseID === undefined || state.caseID && !cases.some(item => item.id === state.caseID))) {
      state.caseID = cases[0].id;
    }
    const fixed = cases.find(item => item.id === state.caseID);
    if (cases.length) {
      casePicker.hidden = false;
      casePicker.append(field("起始回合", select([["","普通试聊"], ...cases.map(item => [item.id, item.title])],
        state.caseID, value => { state.caseID = value; updateOptions(); })));
      casePicker.append(el("p", {class:"hint"}, fixed ? "每次提问都从同一份业务状态开始，结果可在下方对照。" : "普通试聊从空白对话开始。"));
    }
    if (proposed.length) {
      const group = el("div", {class: "options"}, el("span", {class: "field-label"}, "本次试用的提案工具"));
      for (const tool of proposed) {
        const label = tool.name + (tool.draft ? "（草稿）" : "");
        group.append(checkbox(label, state.proposals.has(tool.key), enabled => {
          if (enabled) state.proposals.add(tool.key); else state.proposals.delete(tool.key);
          updateOptions();
        }));
      }
      options.append(group);
    }
    for (const tool of enabledTools(d)) {
      if (fixed?.tools.includes(tool.name)) continue;
      const library = el("div", {class: "stack"});
      const groups = sampleGroups(previewSamples(tool));
      if (!groups.size) continue;
      for (const [args, samples] of groups) {
        const clock = !tool.proposed && tool.name === "get_current_time";
        const groupID = tool.key + "/" + args;
        const valid = samples.some(sample => sample.name === state.samples.get(groupID));
        if (!valid) state.samples.delete(groupID);
        const title = tool.name + (tool.draft ? "（草稿）" : "") + " " + JSON.stringify(samples[0].arguments);
        if (clock || samples.length > 1) {
          const placeholder = clock ? "使用固定时钟" : "选择本次返回的样例";
          const choices = [["", placeholder], ...samples.map(sample => [sample.name, sample.name])];
          library.append(field(title, select(choices, state.samples.get(groupID) || "", value => {
            if (value) state.samples.set(groupID, value); else state.samples.delete(groupID);
          })));
        } else {
          library.append(el("p", {class:"hint"}, title + "　" + samples[0].name));
        }
      }
      options.append(library);
    }
    updateControls();
  }

  function payload() {
    const draft = source.scene(target);
    if (!draft?.id.trim()) throw new Error("请先为试聊 Agent 填写 ID。");
    const state = targetState();
    const tools = enabledTools(draft);
    const result = {scene_id: draft.id, proposals: tools.filter(t => t.proposed).map(t => t.name)};
    const fixed = availableCases(draft).find(item => item.id === state.caseID);
    if (fixed) result.case_id = fixed.id;
    if (draft.origin == null || draft.dirty.size) result.scene = sceneValue(draft);
    const used = new Set(draft.config.skills || []);
    result.skills = source.skillDrafts().filter(skill =>
      used.has(skill.id) && (skill.origin == null || skill.dirty.size)).map(skillValue);
    result.selections = Object.create(null);
    result.fixture_drafts = Object.create(null);
    result.proposal_drafts = [];
    for (const tool of tools) {
      if (fixed?.tools.includes(tool.name)) continue;
      const clock = !tool.proposed && tool.name === "get_current_time";
      if (clock && !state.samples.has(tool.key + "/{}")) continue;
      let samples = tool.samples || [];
      if (tool.draft) {
        if (source.tools().some(other => other.key !== tool.key && other.name === tool.name)) {
          throw new Error("试用工具的名称与其他工具重复 · " + tool.name);
        }
        const definition = toolValue(tool.draft);
        samples = definition.samples;
        if (tool.proposed) result.proposal_drafts.push(definition);
        else result.fixture_drafts[tool.name] = samples;
      }
      for (const [args, group] of sampleGroups(samples)) {
        const selected = state.samples.get(tool.key + "/" + args);
        if (!selected && group.length > 1 && !clock) {
          byID("trial-setup").open = true;
          throw new Error("请在试聊配置里选择 " + tool.name + " " + JSON.stringify(group[0].arguments) + " 本次使用的样例。");
        }
        if (!selected) continue;
        (result.selections[tool.name] ||= []).push(selected);
      }
    }
    return result;
  }

  function showSession(scroll = false) {
    history.replaceChildren();
    if (!active) {
      history.append(el("p", {class:"chat-empty"}, "开启试聊后，可在这里查看回答和执行步骤。"));
    } else {
      const head = el("div", {class:"chat-session"});
      if (sessions.length > 1) {
        const chooser = select(sessions.map((item,i) => [item.id, "会话 " + (i + 1) + " · " + item.scene]),
          active.id, id => {
            active.question = question.value;
            active = sessions.find(item => item.id === id);
            question.value = active.question;
            showSession(true);
          });
        chooser.disabled = !!pending || starting;
        head.append(field("切换会话", chooser));
      } else {
        head.append(el("h3", {}, "当前会话 · " + active.scene));
      }
      if (active.fixed) {
        head.append(el("p", {class:"hint"}, active.fixed.title + " · 每次提问独立运行"), casePreview(active.fixed));
      }
      head.append(section("查看本次完整 system", el("pre", {}, active.system || "")));
      history.append(head);
      for (const turn of active.turns) {
        const block = el("article", {class:"turn"},
          el("div", {class:"bubble user"}, el("p", {class:"role"}, "你"), turn.message));
        if (turn.waiting) block.append(el("p", {class:"hint",role:"status"}, "Agent 正在处理…"));
        if (turn.output) {
          const content = turn.output.type === "json_object" ? printJSON(turn.output.json) : turn.output.text;
          block.append(el("div", {class:"bubble"}, el("p", {class:"role"}, "Agent"), content ?? ""));
        }
        if (turn.valuation) {
          const q = turn.valuation;
          const hasBase = Object.hasOwn(q, "independent_hourly_rate_cents");
          const amount = cents => "¥" + (Number(cents) / 100).toLocaleString("zh-CN") + "/时";
          const price = Number(q.suggested_hourly_rate_cents) > 0 ? amount(q.suggested_hourly_rate_cents) : "信息不足";
          const label = hasBase ? "买家建议时价" : "本人指导时价";
          block.append(section(label, el("div", {}, el("strong", {}, price), el("p", {class:"hint"}, hasBase ?
            "独立估价 " + amount(q.independent_hourly_rate_cents) + " · " + ({full:"完全符合人选", partial:"部分符合人选", independent:"按需求独立估价"}[q.basis]) :
            [q.explanation, ...(q.tag_suggestions || [])].join(" "))), true));
        }
        if (turn.error) block.append(el("p", {class:"local-error"}, turn.error));
        const trace = stepView(turn.steps, turn.duration_ms);
        if (trace) block.append(trace);
        history.append(block);
      }
    }
    updateControls();
    if (scroll) history.scrollTop = history.scrollHeight;
  }

  start.addEventListener("click", async () => {
    if (starting || pending) return;
    starting = true;
    updateControls();
    try {
      const body = payload();
      const result = await api("/api/conversations", "POST", body);
      if (active) active.question = question.value;
      active = {id: result.id, system: result.system, singleTurn: result.single_turn, scene: body.scene_id,
        fixed:result.case, question: result.case?.question || "", turns: [],
        form: inputForm(result.input, source.inputExamples(body.scene_id))};
      sessions.push(active);
      question.value = active.question;
      byID("trial-setup").open = false;
      source.notify("");
    } catch (error) {
      source.notify(error.message, true);
    } finally {
      starting = false;
      showSession(true);
      if (active) focusInput();
    }
  });

  byID("composer").addEventListener("submit", async event => {
    event.preventDefault();
    if (!active || pending || starting) return;
    const session = active;
    let message;
    try {
      message = session.form ? session.form.read() : question.value;
      if (!session.form && !message.trim()) return;
    } catch (error) {
      source.notify(error.message, true); return;
    }
    source.notify("");
    const turn = {message: typeof message === "string" ? message : printJSON(message), waiting: true};
    session.turns.push(turn);
    question.value = "";
    pending = new AbortController();
    showSession(true);
    try {
      const data = await api("/api/conversations/" + encodeURIComponent(session.id) + "/turns",
        "POST", {message}, pending.signal);
      Object.assign(turn, data);
    } catch (error) {
      turn.steps = error.details?.steps;
      turn.duration_ms = error.details?.duration_ms;
      turn.error = error.name === "AbortError" ? "本轮已取消。" : error.message;
      if (session === active && !session.form && !question.value) question.value = turn.message;
    } finally {
      turn.waiting = false;
      pending = null;
      showSession(true);
      focusInput();
    }
  });
  stop.addEventListener("click", () => pending?.abort());
  byID("composer").addEventListener("keydown", event => {
    if (event.key === "Enter" && !event.isComposing && (event.ctrlKey || event.metaKey)) {
      event.preventDefault(); byID("composer").requestSubmit();
    }
  });
  showSession();
  return {
    choose(key) { target = key; updateOptions(); },
    rekey(kind, oldKey, newKey) {
      if (kind === "scene") {
        if (settings.has(oldKey) && newKey) settings.set(newKey, settings.get(oldKey));
        settings.delete(oldKey);
        if (target === oldKey) target = newKey || "";
      }
      if (kind !== "tool") return;
      for (const state of settings.values()) {
        if (state.proposals.delete(oldKey) && newKey) state.proposals.add(newKey);
        for (const [key, name] of state.samples) {
          if (!key.startsWith(oldKey + "/")) continue;
          state.samples.delete(key);
          if (newKey) state.samples.set(newKey + key.slice(oldKey.length), name);
        }
      }
    },
    update: updateOptions
  };
}
