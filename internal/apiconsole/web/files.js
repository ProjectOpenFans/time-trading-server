import {parseLLMJSON} from "./llm.js";

export async function fileRequest(path, method = "GET", body) {
  const options = { method, credentials: "same-origin" };
  if (body !== undefined) {
    options.headers = { "Content-Type": "application/json" };
    options.body = JSON.stringify(body);
  }
  const response = await fetch(path, options);
  const data = parseLLMJSON(await response.text());
  if (!response.ok) throw new Error(data.message || ("HTTP " + response.status));
  return {data, status: response.status};
}

export async function uploadFile(file, purpose, draftID) {
  const base = draftID ? "/api/buy-requests/" + encodeURIComponent(draftID) + "/uploads" : "/api/uploads";
  const {data: upload} = await fileRequest(base, "POST", {
    name: file.name, purpose, size_bytes: file.size, content_type: file.type
  });
  const sent = await fetch(upload.upload_url, {
    method: "PUT", headers: upload.headers, body: file, credentials: "omit", referrerPolicy: "no-referrer"
  });
  if (!sent.ok) throw new Error("COS 上传失败（HTTP " + sent.status + "）");
  const {data} = await fileRequest(base + "/" + encodeURIComponent(upload.file_id) + "/complete", "POST", {});
  return data.file;
}

export function displayFile(parent, file) {
  const row = document.createElement("p");
  const link = document.createElement("a");
  link.href = file.url;
  link.target = "_blank";
  link.rel = "noopener";
  link.textContent = file.name;
  const download = document.createElement("a");
  download.href = file.url + "?download=1";
  download.textContent = "下载";
  row.append(link, " · " + file.size_bytes + " 字节 · ", download, " · " + file.file_id);
  parent.append(row);
  if (file.content_type.startsWith("image/")) {
    const image = document.createElement("img");
    image.alt = file.name;
    image.src = file.url;
    image.width = 96;
    image.loading = "lazy";
    parent.append(image);
  }
}

export function setupFilePanel() {
  const button = document.getElementById("file-upload");
  const kind = document.getElementById("file-purpose");
  const draft = document.getElementById("file-draft");
  const picker = document.getElementById("file-picker");
  const output = document.getElementById("file-result");
  function update() {
    draft.closest("label").hidden = kind.value !== "trade";
    picker.accept = "image/jpeg,image/png,image/webp" + (kind.value === "avatar" ? "" : ",application/pdf");
  }
  kind.addEventListener("change", update);
  update();
  button.addEventListener("click", async () => {
    const file = picker.files[0];
    if (!file) { output.textContent = "请先选择文件"; return; }
    button.disabled = true;
    output.textContent = "正在上传并核验文件…";
    try {
      const saved = await uploadFile(file, kind.value, kind.value === "trade" ? draft.value : "");
      output.textContent = "已确认上传";
      displayFile(output, saved);
    } catch (error) {
      output.textContent = error.message;
    } finally {
      button.disabled = false;
    }
  });
}
