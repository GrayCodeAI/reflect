const maxFileBytes = 8 * 1024 * 1024;

function node(tag, content = "") {
  const element = document.createElement(tag);
  element.textContent = content;
  return element;
}

function previewFormat(file) {
  const ext = file.name.split(".").at(-1).toLowerCase();
  if (["docx", "pptx", "xlsx"].includes(ext)) return ext;
  if (["png", "gif", "jpg", "jpeg"].includes(ext)) return "image";
  if (["md", "markdown"].includes(ext)) return "markdown";
  return "text";
}

// Markdown is a local text view. Create elements directly so embedded HTML,
// links and image references cannot execute or trigger external requests.
function markdown(text) {
  const lines = text.split("\n");
  if (lines.length > 1500) return node("pre", text);
  const article = node("article");
  let fence, list, paragraph;
  for (const line of lines) {
    if (/^\s*```/.test(line)) {
      list = paragraph = undefined;
      if (fence) fence = undefined;
      else { fence = node("pre"); article.append(fence); }
      continue;
    }
    if (fence) { fence.append(document.createTextNode(line + "\n")); continue; }
    const heading = /^(#{1,6})\s+(.+)$/.exec(line);
    if (heading) {
      article.append(node("h" + Math.min(6, heading[1].length + 1), heading[2]));
      list = paragraph = undefined;
    } else if (/^\s*[-*+]\s+/.test(line)) {
      paragraph = undefined;
      if (!list) { list = node("ul"); article.append(list); }
      list.append(node("li", line.replace(/^\s*[-*+]\s+/, "")));
    } else if (!line.trim()) {
      list = paragraph = undefined;
    } else {
      list = undefined;
      if (!paragraph) { paragraph = node("p"); article.append(paragraph); }
      else paragraph.append(document.createTextNode(" "));
      paragraph.append(document.createTextNode(line));
    }
  }
  return article;
}

export function mountDocumentPreview(request) {
  const el = id => document.getElementById(id);
  const dialog = el("document-preview");
  const input = el("preview-file");
  const output = el("preview-content");
  const pages = el("preview-pages");
  const status = el("preview-status");
  const source = el("preview-source");
  let data, pending, image;
  function clear() {
    pending?.abort();
    pending = data = undefined;
    output.replaceChildren();
    if (image) URL.revokeObjectURL(image);
    image = undefined;
    pages.replaceChildren();
    pages.parentElement.hidden = source.parentElement.hidden = true;
    status.textContent = "";
  }
  function draw() {
    if (!data) return;
    output.replaceChildren();
    const section = data.sections?.[pages.selectedIndex];
    if (data.kind === "xlsx" && section) {
      const table = node("table");
      table.setAttribute("aria-label", section.title);
      for (const cells of section.rows ?? []) {
        const row = table.insertRow();
        for (const cell of cells ?? []) row.insertCell().textContent = cell;
      }
      output.append(table);
    } else if (data.kind === "markdown" && !source.checked) {
      output.append(markdown(data.text ?? ""));
    } else {
      output.append(node("pre", section?.text ?? data.text ?? ""));
    }
  }
  el("open-document-preview").addEventListener("click", () => dialog.showModal());
  el("close-document-preview").addEventListener("click", () => dialog.close());
  el("disconnect").addEventListener("click", () => { if (dialog.open) dialog.close(); });
  dialog.addEventListener("close", () => { clear(); input.value = ""; });
  pages.addEventListener("change", draw);
  source.addEventListener("change", draw);
  input.addEventListener("change", async () => {
    clear();
    const file = input.files[0];
    if (!file) return;
    if (file.size > maxFileBytes) { status.textContent = "Choose a file of 8 MiB or less."; return; }
    const controller = new AbortController();
    pending = controller;
    status.textContent = "Reading " + file.name + "…";
    try {
      const format = previewFormat(file);
      const response = await request("/web/document-preview?format=" + format, {
        method: "POST", headers: { "Content-Type": "application/octet-stream" }, body: file, signal: controller.signal,
      });
      if (format === "image") {
        const blob = await response.blob();
        if (pending !== controller) return;
        if (blob.type !== "image/png") throw new Error("Invalid raster preview");
        image = URL.createObjectURL(blob);
        const img = node("img");
        img.src = image;
        img.alt = file.name;
        output.append(img);
      } else {
        const parsed = await response.json();
        if (pending !== controller) return;
        data = parsed;
        pages.parentElement.hidden = !data.sections?.length;
        (data.sections ?? []).forEach((section, i) => pages.add(new Option(section.title || "Page " + (i + 1), String(i))));
        source.checked = false;
        source.parentElement.hidden = format !== "markdown";
        draw();
      }
      status.textContent = data?.truncated ? "Showing a partial preview of " + file.name : file.name;
    } catch (error) {
      if (pending === controller) status.textContent = error.message;
    }
  });
}
