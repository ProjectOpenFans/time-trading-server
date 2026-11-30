import {createLLMForm, parseLLMJSON} from "./llm.js";

const form = document.getElementById("request-form");
const controls = document.getElementById("controls");
const fields = document.getElementById("fields");
const operation = document.getElementById("operation");
const next = document.getElementById("next");
const identity = document.getElementById("identity");
const lastRequest = document.getElementById("last-request");
const requestDetail = document.getElementById("request-detail");
const requestBody = document.getElementById("request-body");
const responseBody = document.getElementById("response-body");
const statusOutput = document.getElementById("status");
const llmPath = "/api-console/llm/complete";
const llmForm = location.protocol === "file:" ? null : createLLMForm();

function resetPreview(requestLabel, status) {
  lastRequest.textContent = requestLabel;
  statusOutput.textContent = status;
  statusOutput.dataset.state = "pending";
  requestDetail.hidden = true;
  requestBody.textContent = "";
  responseBody.textContent = "";
  responseBody.hidden = true;
}

function field(name) {
  return form.elements.namedItem(name);
}

function localDateTime(date) {
  const offset = date.getTimezoneOffset() * 60000;
  return new Date(date.getTime() - offset).toISOString().slice(0, 16);
}

function defaultTime(daysAhead, hour) {
  const date = new Date();
  date.setDate(date.getDate() + daysAhead);
  date.setHours(hour, 0, 0, 0);
  return localDateTime(date);
}

field("from").value = defaultTime(0, 0);
field("to").value = defaultTime(7, 0);
field("start_at").value = defaultTime(2, 10);
field("end_at").value = defaultTime(2, 11);

function selectedRequest() {
  const { route, fields } = operation.selectedOptions[0].dataset;
  const [method, path] = route.split(" ");
  return { method, path, names: fields ? fields.split(" ") : [] };
}

function setNextCursor(cursor) {
  next.value = cursor || "";
  next.disabled = !next.value;
}

function selectOperation() {
  const { method, path, names } = selectedRequest();
  llmForm?.setActive(path === llmPath);
  const visible = new Set(names);
  for (const match of path.matchAll(/:(\w+)/g)) visible.add(match[1]);
  fields.hidden = visible.size === 0;
  for (const input of fields.querySelectorAll("input, select, textarea")) {
    input.disabled = !visible.has(input.name);
    input.closest("label").hidden = input.disabled;
  }
  document.getElementById("route").textContent = method + " " + path;
  field("cursor").value = "";
  next.hidden = !visible.has("cursor");
  setNextCursor("");
}

operation.addEventListener("change", selectOperation);
form.addEventListener("input", ({ target }) => {
  if (target.name === "bookingId") field("expected_version").value = "";
  if (["role", "status", "limit", "cursor"].includes(target.name)) {
    if (target.name !== "cursor") field("cursor").value = "";
    setNextCursor("");
  }
});
selectOperation();
if (location.protocol !== "file:") {
  controls.disabled = false;
  identity.textContent = "当前账号待查询";
}

const examples = document.getElementById("examples");
examples.hidden = location.protocol === "file:" || !examples.querySelector("[data-example-email]");
examples.addEventListener("click", event => {
  const button = event.target.closest("button");
  if (!button) return;
  let route;
  if (button.dataset.exampleEmail) {
    route = "POST /api/auth/login";
    field("email").value = button.dataset.exampleEmail;
    field("password").value = document.getElementById("example-password").textContent;
  } else {
    route = "GET /api/bookings/:bookingId";
    field("bookingId").value = button.dataset.exampleBooking;
    field("expected_version").value = "";
  }
  operation.selectedIndex = operation.querySelector('option[data-route="' + route + '"]').index;
  selectOperation();
  form.requestSubmit();
});

function readValue(name) {
  const input = field(name);
  if (name === "tags") return input.value.split("\n").filter(tag => tag.trim() !== "");
  if (input.type === "number") return input.value === "" ? undefined : input.valueAsNumber;
  if (input.type === "datetime-local" && input.value) return new Date(input.value).toISOString();
  return input.value;
}

function buildRequest(method, pattern, names) {
  let path = pattern.replace(/:(\w+)/g, (_, name) => encodeURIComponent(field(name).value));
  const query = new URLSearchParams();
  const body = {};
  for (const name of names) {
    if (method === "GET") {
      const value = field(name).type === "datetime-local" ? readValue(name) : field(name).value;
      if (value !== "") query.set(name, value);
    } else {
      const value = readValue(name);
      if (value !== undefined) body[name] = value;
    }
  }
  if (query.size) path += "?" + query.toString();
  return { path, body: method !== "GET" && names.length ? body : undefined };
}

function applyResponse(pattern, data) {
  if (data?.user) {
    identity.textContent = "当前账号 " + data.user.email + " · ID " + data.user.id;
    field("password").value = "";
  }
  if (pattern === "/api/auth/logout") {
    identity.textContent = "当前未登录";
  }
  if (data?.availability) field("availabilityId").value = data.availability.id;
  if (pattern === "/api/profile" && data?.profile) {
    const profile = data.profile;
    for (const name of ["handle", "nickname", "city", "gender", "bio", "avatar", "expected_hourly_rate_cents"]) {
      field(name).value = profile[name] ?? "";
    }
    field("tags").value = profile.tags.join("\n");
  }
  if (pattern.startsWith("/api/users/:userId/")) field("seller_id").value = field("userId").value;
  if (data?.booking) {
    const { id, version, seller_id, latest_offer } = data.booking;
    field("bookingId").value = id;
    field("expected_version").value = version;
    field("seller_id").value = seller_id;
    field("start_at").value = localDateTime(new Date(latest_offer.start_at));
    field("end_at").value = localDateTime(new Date(latest_offer.end_at));
    field("price_cents").value = latest_offer.price_cents;
    field("title").value = latest_offer.title;
  }
  if (data && "next_cursor" in data) setNextCursor(data.next_cursor);
}

form.addEventListener("submit", async event => {
  event.preventDefault();
  if (controls.disabled) return;
  if (event.submitter === next) field("cursor").value = next.value;
  const { method, path: pattern, names } = selectedRequest();
  resetPreview(method + " " + pattern, "请求中…");
  setNextCursor("");
  controls.disabled = true;
  try {
    let request;
    if (pattern === llmPath) {
      request = { path: pattern, body: await llmForm.request(event.submitter?.id === "llm-continue") };
    } else {
      request = buildRequest(method, pattern, names);
    }
    const { path, body } = request;
    lastRequest.textContent = method + " " + path;
    const options = { method, credentials: "same-origin" };
    if (body !== undefined) {
      options.headers = { "Content-Type": "application/json" };
      options.body = JSON.stringify(body);
      const preview = { ...body };
      if ("password" in preview) preview.password = "••••••";
      requestBody.textContent = JSON.stringify(preview, (key, value) => {
        if (key === "url" && typeof value === "string" && value.startsWith("data:image/") && value.length > 160) {
          return value.slice(0, 80) + "…（" + value.length + " 字符）";
        }
        return value;
      }, 2);
      requestDetail.hidden = false;
    }
    const response = await fetch(path, options);
    lastRequest.textContent = method + " " + path;
    const raw = await response.text();
    statusOutput.textContent = "HTTP " + response.status;
    statusOutput.dataset.state = response.ok ? "success" : "error";
    responseBody.textContent = raw || "（空响应正文）";
    responseBody.hidden = false;
    let data;
    if (raw && response.headers.get("Content-Type")?.includes("application/json")) {
      try {
        data = pattern === llmPath ? parseLLMJSON(raw) : JSON.parse(raw);
      } catch {
        return;
      }
      responseBody.textContent = JSON.stringify(data, null, 2);
    }
    if (response.ok) {
      if (pattern === llmPath) llmForm.receive(body, data);
      else applyResponse(pattern, data);
    }
    if (data?.code === "unauthorized") identity.textContent = "当前未登录";
  } catch (error) {
    statusOutput.textContent = "请求失败";
    statusOutput.dataset.state = "error";
    responseBody.textContent = error.message;
    responseBody.hidden = false;
  } finally {
    controls.disabled = false;
  }
});
