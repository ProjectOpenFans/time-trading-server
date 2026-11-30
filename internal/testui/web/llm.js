export function parseLLMJSON(text) {
  return JSON.parse(text, (key, value, context) => {
    if (typeof value === "number" && context?.source && JSON.stringify(value) !== context.source) {
      return JSON.rawJSON(context.source);
    }
    return value;
  });
}

export function createLLMForm() {
  const byID = id => document.getElementById("llm-" + id);
  const fields = byID("fields");
  const functions = byID("functions");
  const results = byID("result-fields");
  const next = byID("continue");
  const choice = byID("tool-choice");
  const samples = parseLLMJSON(byID("samples").textContent) || [];
  let history = null;

  function clearResults() {
    history = null;
    results.replaceChildren();
    byID("results").hidden = true;
    next.hidden = true;
    next.disabled = true;
  }

  function updateFunctionChoices() {
    const previous = choice.value;
    const group = choice.querySelector("optgroup");
    group.replaceChildren();
    for (const input of functions.querySelectorAll("[data-function-name]")) {
      const name = input.value.trim();
      if (name) group.append(new Option(name, "function:" + name));
    }
    choice.value = previous;
    for (const option of choice.options) {
      option.disabled = !functions.children.length && !["", "none"].includes(option.value);
    }
    if (choice.selectedIndex < 0 || choice.selectedOptions[0].disabled) choice.value = "";
  }

  function addFunction(definition = {}) {
    const row = byID("function-template").content.firstElementChild.cloneNode(true);
    row.querySelector("[data-function-name]").value = definition.name || "";
    row.querySelector("[data-function-description]").value = definition.description || "";
    row.querySelector("[data-function-parameters]").value = definition.parameters
      ? JSON.stringify(definition.parameters, null, 2) : "";
    row.querySelector("[data-remove-function]").addEventListener("click", () => {
      row.remove();
      updateFunctionChoices();
      clearResults();
    });
    functions.append(row);
    updateFunctionChoices();
    clearResults();
    return row;
  }

  function loadSample() {
    const sample = samples[byID("example").value];
    byID("options").open = Boolean(sample.image_url || sample.model || sample.format || sample.tools?.length || sample.extra_body);
    byID("prompt").value = sample.prompt;
    byID("system").value = sample.system || "";
    byID("model").value = sample.model || "";
    byID("format").value = sample.format || "";
    byID("image-url").value = sample.image_url || "";
    byID("images").value = "";
    byID("extra").value = sample.extra_body ? JSON.stringify(sample.extra_body, null, 2) : "";
    functions.replaceChildren();
    updateFunctionChoices();
    for (const tool of sample.tools || []) addFunction(tool.function);
    choice.value = sample.tool_choice || "";
    clearResults();
  }

  byID("example").addEventListener("change", loadSample);
  byID("add-function").addEventListener("click", () => addFunction().querySelector("input").focus());
  fields.addEventListener("input", event => {
    if (event.target.matches("[data-function-name]")) updateFunctionChoices();
    if (functions.contains(event.target) || event.target.matches("#llm-prompt, #llm-system, #llm-model, #llm-image-url, #llm-images")) {
      clearResults();
    }
  });
  if (samples.length) loadSample();

  function jsonObject(input, label) {
    const text = input.value.trim();
    if (!text) return undefined;
    if (!text.startsWith("{")) throw new Error(label + "需要 JSON 对象");
    try {
      return parseLLMJSON(text);
    } catch {
      throw new Error(label + "需要有效的 JSON");
    }
  }

  function readImage(file) {
    return new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(reader.result);
      reader.onerror = () => reject(new Error("无法读取图片 " + file.name));
      reader.readAsDataURL(file);
    });
  }

  async function initialMessages() {
    const messages = [];
    const system = byID("system").value;
    if (system.trim()) messages.push({ role: "system", content: system });
    const prompt = byID("prompt").value;
    const images = [];
    const url = byID("image-url").value.trim();
    if (url) images.push(url);
    for (const file of byID("images").files) images.push(await readImage(file));
    if (!images.length) {
      if (!prompt.trim()) throw new Error("请填写用户输入或选择图片");
      messages.push({ role: "user", content: prompt });
      return messages;
    }
    const content = [];
    if (prompt.trim()) content.push({ type: "text", text: prompt });
    for (const image of images) content.push({ type: "image_url", image_url: { url: image } });
    messages.push({ role: "user", content });
    return messages;
  }

  async function request(continuing) {
    let messages;
    if (continuing) {
      if (!history) throw new Error("没有待回填的工具调用");
      messages = [...history];
      for (const input of results.querySelectorAll("textarea")) {
        if (!input.value.trim()) throw new Error("请填写调用 " + input.dataset.callId + " 的结果");
        messages.push({ role: "tool", tool_call_id: input.dataset.callId, content: input.value });
      }
    } else {
      clearResults();
      messages = await initialMessages();
    }
    const body = { messages };
    const model = byID("model").value.trim();
    if (model) body.model = model;
    if (byID("format").value) body.response_format = { type: byID("format").value };
    const tools = [];
    for (const row of functions.children) {
      const name = row.querySelector("[data-function-name]").value.trim();
      const description = row.querySelector("[data-function-description]").value;
      const parameters = jsonObject(row.querySelector("[data-function-parameters]"), "函数参数定义");
      tools.push({ type: "function", function: { name, description: description || undefined, parameters } });
    }
    if (tools.length) body.tools = tools;
    if (choice.value.startsWith("function:")) {
      body.tool_choice = { type: "function", function: { name: choice.value.slice("function:".length) } };
    } else if (choice.value) {
      body.tool_choice = choice.value;
    }
    body.extra_body = jsonObject(byID("extra"), "额外参数");
    return body;
  }

  function receive(body, response) {
    clearResults();
    const turn = response.choices.find(candidate => candidate.finish_reason === "tool_calls");
    if (!turn) return;
    history = [...body.messages, turn.message];
    for (const call of turn.message.tool_calls) {
      const row = document.createElement("fieldset");
      row.className = "llm-tool-result";
      const legend = document.createElement("legend");
      legend.textContent = call.function.name + " · " + call.id;
      const args = document.createElement("pre");
      args.textContent = call.function.arguments;
      const label = document.createElement("label");
      label.textContent = "模拟结果";
      const input = document.createElement("textarea");
      input.dataset.callId = call.id;
      input.rows = 2;
      label.append(input);
      row.append(legend, args, label);
      results.append(row);
    }
    byID("results").hidden = false;
    next.hidden = false;
    next.disabled = false;
  }

  function setActive(active) {
    clearResults();
    fields.hidden = !active;
    fields.disabled = !active;
  }

  return { setActive, request, receive };
}
