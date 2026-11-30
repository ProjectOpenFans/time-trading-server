export function element(tag, attributes = {}, ...children) {
  const node = document.createElement(tag);
  node.append(...children.filter(child => child != null));
  for (const [key, value] of Object.entries(attributes)) {
    if (value == null) continue;
    if (key.startsWith("on")) {
      node.addEventListener(key.slice(2), value);
    } else if (["value", "checked", "disabled", "hidden", "open"].includes(key)) {
      node[key] = value;
    } else {
      node.setAttribute(key, value);
    }
  }
  return node;
}

export function button(label, action, style = "") {
  return element("button", {type: "button", class: style, onclick: action}, label);
}

export function field(label, control) {
  return element("label", {class: "field"}, element("span", {}, label), control);
}

export function input(value, change, attributes = {}) {
  return element("input", {type: "text", value, oninput: e => change(e.target.value), ...attributes});
}

export function area(value, change, attributes = {}) {
  return element("textarea", {rows: 4, value, oninput: e => change(e.target.value), ...attributes});
}

export function select(options, value, change) {
  return element("select", {value, onchange: e => change(e.target.value)},
    ...options.map(([id, label]) => element("option", {value: id}, label)));
}

export function checkbox(label, checked, change) {
  return element("label", {class: "check-option"},
    element("input", {type: "checkbox", checked, onchange: e => change(e.target.checked)}),
    element("span", {}, label));
}

export function section(label, body, open = false) {
  return element("details", {class: "surface-details", open}, element("summary", {}, label),
    element("div", {class: "details-body"}, body));
}

export function printJSON(value) {
  return JSON.stringify(value, null, 2);
}

function readJSON(text) {
  return JSON.parse(text, (key, value, context) => {
    if (typeof JSON.rawJSON === "function" && typeof value === "number" && context?.source && JSON.stringify(value) !== context.source) {
      return JSON.rawJSON(context.source);
    }
    return value;
  });
}

export function cloneJSON(value) {
  return readJSON(JSON.stringify(value));
}

export function parseJSON(text, label, objectOnly = false) {
  let value;
  try {
    value = readJSON(text);
  } catch (cause) {
    throw new Error(label + "需要有效的 JSON。" + cause.message);
  }
  if (objectOnly && (value === null || typeof value !== "object" || Array.isArray(value) || JSON.isRawJSON?.(value))) {
    throw new Error(label + "需要一个 JSON 对象。");
  }
  return value;
}

export function canonicalJSON(value) {
  if (typeof value === "number" || JSON.isRawJSON?.(value)) {
    const [mantissa, exp = "0"] = JSON.stringify(value).toLowerCase().split("e");
    const [whole, fraction = ""] = mantissa.replace("-", "").split(".");
    const digits = (whole + fraction).replace(/^0+/, "");
    if (!digits) return "0";
    const significant = digits.replace(/0+$/, "");
    const power = BigInt(exp) + BigInt(digits.length - significant.length - fraction.length);
    return (mantissa.startsWith("-") ? "-" : "") + significant + "e" + power;
  }
  if (Array.isArray(value)) return "[" + value.map(canonicalJSON).join(",") + "]";
  if (value && typeof value === "object") {
    return "{" + Object.keys(value).sort().map(key =>
      JSON.stringify(key) + ":" + canonicalJSON(value[key])).join(",") + "}";
  }
  return JSON.stringify(value);
}

export async function api(path, method = "GET", body, signal) {
  const options = {method, signal, cache: "no-store", credentials: "same-origin"};
  if (body !== undefined) {
    options.headers = {"Content-Type": "application/json"};
    options.body = JSON.stringify(body);
  }
  const response = await fetch(path, options);
  if (response.status === 204) return {};
  const text = await response.text();
  let value;
  if (text) {
    try { value = readJSON(text); } catch {
      throw new Error("本地服务返回了无法读取的响应（HTTP " + response.status + "）。");
    }
  }
  if (!response.ok) {
    const error = new Error(value?.message || "本地请求失败（HTTP " + response.status + "）。");
    error.details = value;
    error.status = response.status;
    throw error;
  }
  return value || {};
}
