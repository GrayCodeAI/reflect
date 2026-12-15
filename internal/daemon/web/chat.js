import { setTerminalSession } from "./terminal.js";
import { mountDocumentPreview } from "/web/document-preview.js";

const el = id => document.getElementById(id);
let key = "";
let current = "";
let sessions = [];
let offset = 0;
let busy = false;
let generation;
let imagePolicy;
let uploads = [];

function previewFile(blob, label) {
  const img = document.createElement("img");
  img.className = "attached-image";
  img.alt = label;
  img.src = URL.createObjectURL(blob);
  img.dataset.preview = img.src;
  return img;
}

function releaseImages(node) {
  for (const img of node.querySelectorAll("img[data-preview]")) URL.revokeObjectURL(img.dataset.preview);
}

function drawUploads() {
  const group = el("selected-images");
  releaseImages(group);
  group.replaceChildren();
  uploads.forEach((file, i) => {
    const figure = document.createElement("figure");
    const remove = document.createElement("button");
    remove.type = "button";
    remove.textContent = "Remove";
    remove.setAttribute("aria-label", "Remove " + file.name);
    remove.disabled = busy;
    remove.addEventListener("click", () => { uploads.splice(i, 1); drawUploads(); });
    figure.append(previewFile(file, file.name), remove);
    group.append(figure);
  });
  el("prompt").required = !uploads.length;
}

el("images").addEventListener("change", () => {
  const next = uploads.concat(Array.from(el("images").files || []));
  el("images").value = "";
  if (!imagePolicy?.enabled) return;
  if (next.length > imagePolicy.max_images ||
    next.some(file => !imagePolicy.media_types.includes(file.type) || file.size > imagePolicy.max_image_bytes) ||
    next.reduce((sum, file) => sum + file.size, 0) > imagePolicy.max_total_bytes) {
    const formats = imagePolicy.media_types.map(type => type.split("/")[1].toUpperCase()).join(", ");
    el("status").textContent = "Choose up to " + imagePolicy.max_images + " images (" + formats + "), " +
      (imagePolicy.max_image_bytes / 1048576) + " MiB each and " + (imagePolicy.max_total_bytes / 1048576) + " MiB total.";
    return;
  }
  uploads = next;
  drawUploads();
  el("status").textContent = "";
});

function encodeFile(file) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve({ media_type: file.type, data: String(reader.result).split(",")[1] });
    reader.onerror = () => reject(new Error("Cannot read " + file.name));
    reader.readAsDataURL(file);
  });
}

function remember(value) {
  key = value;
  try {
    if (value) sessionStorage.setItem("reflect-web-key", value);
    else sessionStorage.removeItem("reflect-web-key");
  } catch { /* The connection still works when browser storage is disabled. */ }
}

async function request(path, options = {}) {
  const headers = new Headers(options.headers);
  headers.set("Authorization", "Bearer " + key);
  for (let retry = 0; ; retry++) {
    const response = await fetch(path, { ...options, headers, mode: "same-origin",
      redirect: "error", credentials: "omit", cache: "no-store" });
    if (response.ok) return response;
    if (response.status === 429 && !options.method && retry < 3) {
      el("status").textContent = "Waiting for the daemon’s request limit…";
      const delay = Number(response.headers.get("Retry-After")) || 2;
      await new Promise(resolve => setTimeout(resolve, Math.min(delay, 10) * 1000));
      continue;
    }
    const error = await response.json().catch(() => ({}));
    throw new Error(error.details || error.error || error.reason || ("Request failed (" + response.status + ")"));
  }
}

let activityRequest = 0;
let activitySession = "";
let reminderEdit;
let writingReminder = false;

function closeReminder() {
  reminderEdit = undefined;
  el("reminder-form").hidden = true;
  el("reminder-form").reset();
}

function openReminder(item) {
  if (busy || writingReminder || !current) return;
  reminderEdit = { session: current, item };
  el("reminder-status").textContent = "";
  el("reminder-prompt").value = item?.prompt || "";
  const due = item ? new Date(item.due_at) : new Date(Date.now() + 5 * 60000);
  const local = new Date(due.getTime() - due.getTimezoneOffset() * 60000);
  el("reminder-due").value = local.toISOString().slice(0, 19);
  el("reminder-interval").value = item?.interval || "";
  el("repeat-label").hidden = Boolean(item);
  el("reminder-form").hidden = false;
  el("reminder-prompt").focus();
}

async function writeReminder(sessionID, item, method, input) {
  if (busy || writingReminder || current !== sessionID) return;
  writingReminder = true;
  syncReminderControls();
  el("reminder-status").textContent = "Saving…";
  const path = "/web/sessions/" + encodeURIComponent(sessionID) + "/reminders" +
    (item ? "/" + encodeURIComponent(item.id) : "");
  const headers = {};
  if (item?.updated_at) headers["If-Match"] = JSON.stringify(item.updated_at);
  if (input) headers["Content-Type"] = "application/json";
  try {
    await request(path, {method, headers, body: input && JSON.stringify(input)});
    if (current !== sessionID) return;
    closeReminder();
    el("reminder-status").textContent = method === "DELETE" ? "Reminder removed." : "Reminder saved.";
    await refreshActivity();
  } catch (error) {
    if (current === sessionID) el("reminder-status").textContent = error.message;
  } finally {
    writingReminder = false;
    syncReminderControls();
  }
}

function syncReminderControls() {
  for (const field of el("session-activity").querySelectorAll("form input, button:not(#refresh-activity)")) {
    field.disabled = busy || writingReminder;
  }
}

function renderActivityGroup(target, label, entries, render) {
  if (!entries?.length) return;
  const heading = document.createElement("strong");
  heading.textContent = label;
  const list = document.createElement("ul");
  for (const entry of entries) {
    const row = document.createElement("li");
    render(row, entry);
    list.append(row);
  }
  target.append(heading, list);
}

function workflowStatus(status) {
  return ({ in_progress: "In progress", incomplete: "Incomplete", completed: "Completed", failed: "Failed",
    timed_out: "Timed out", cancelled: "Cancelled", ended: "Ended" })[status] || "Unknown";
}

function renderWorkflow(row, run, expanded) {
  const details = document.createElement("details");
  details.dataset.run = String(run.seq);
  details.open = expanded.has(details.dataset.run);
  const summary = document.createElement("summary");
  const label = run.turn ? "Turn " + run.turn : "Tool run";
  summary.textContent = [label, workflowStatus(run.status),
    run.started_at && new Date(run.started_at).toLocaleString()].filter(Boolean).join(" · ");
  const steps = document.createElement("ol");
  for (const step of run.steps || []) {
    const entry = document.createElement("li");
    const name = step.workflow ? step.name + " · " + step.workflow : step.name;
    entry.textContent = name + " · " + workflowStatus(step.status);
    if (step.definition?.length) {
      const list = document.createElement("ul");
      for (const [index, declaration] of step.definition.entries()) {
        const line = document.createElement("li");
        line.textContent = [declaration.name || ("Step " + (index + 1)), declaration.tool, "Defined"].filter(Boolean).join(" · ");
        list.append(line);
      }
      entry.append(list);
    }
    steps.append(entry);
  }
  details.append(summary, steps);
  row.append(details);
}

async function refreshActivity() {
  const id = current;
  if (!id) return;
  const attempt = ++activityRequest;
  const target = el("activity-list");
  const expanded = new Set(Array.from(target.querySelectorAll("details[open][data-run]"), entry => entry.dataset.run));
  target.textContent = "Loading session activity…";
  try {
    const response = await request(`/web/sessions/${encodeURIComponent(id)}/activity`);
    const data = await response.json();
    if (current !== id || attempt !== activityRequest) return;
    const controls = data.schedule_controls || {};
    el("new-reminder").hidden = !controls.create;
    if (!controls.create) closeReminder();
    target.replaceChildren();
    renderActivityGroup(target, "Goals", data.goals, (row, goal) => { row.textContent = goal; });
    renderActivityGroup(target, "Shared tasks", data.tasks, (row, task) => {
      row.textContent = [task.subject, task.status, task.owner].filter(Boolean).join(" · ");
    });
    renderActivityGroup(target, "Scheduled reminders", data.reminders, (row, item) => {
      row.textContent = new Date(item.due_at).toLocaleString() +
        (item.recurring ? " · Every " + (item.interval || "5m") : "") + " · " + item.prompt;
      for (const [label, allowed, action] of [
        ["Edit", controls.create, () => openReminder(item)],
        ["Remove", controls.remove, () => writeReminder(id, item, "DELETE")],
      ]) {
        if (!allowed) continue;
        const button = document.createElement("button");
        button.type = "button";
        button.textContent = label;
        button.setAttribute("aria-label", label + " reminder: " + item.prompt);
        button.addEventListener("click", action);
        row.append(" ", button);
      }
    });
    renderActivityGroup(target, "Background jobs", data.jobs, (row, item) => {
      row.textContent = (item.label || item.id) + " · " + item.status;
    });
    renderActivityGroup(target, "Child sessions", data.children, (row, child) => {
      const summary = document.createElement("span");
      const parts = [child.name || child.id];
      if (child.worktree) {
        parts.push(child.worktree.branch + " (+" + child.worktree.commits_ahead + ", dirty:" + (child.worktree.dirty_files ? child.worktree.dirty_files.length : 0) + ")");
        if (child.worktree.has_conflicts) parts.push("CONFLICTS");
      }
      summary.textContent = parts.join(" · ");
      const openBtn = document.createElement("button");
      openBtn.type = "button";
      openBtn.textContent = "Open";
      openBtn.addEventListener("click", () => openSession(child));
      row.append(summary, " ", openBtn);

      if (child.worktree && child.worktree.branch) {
        const diffPre = document.createElement("pre");
        diffPre.className = "child-diff";
        diffPre.hidden = true;

        const diffBtn = document.createElement("button");
        diffBtn.type = "button";
        diffBtn.textContent = "Diff";
        diffBtn.addEventListener("click", async () => {
          if (!diffPre.hidden) { diffPre.hidden = true; return; }
          try {
            const resp = await request(`/v1/sessions/${encodeURIComponent(id)}/children/${encodeURIComponent(child.id)}/diff`);
            const payload = await resp.json();
            diffPre.textContent = payload.diff || "No changes.";
            diffPre.hidden = false;
          } catch (err) {
            el("status").textContent = err.message;
          }
        });
        row.append(" ", diffBtn);

        for (const [label, strategy] of [["Merge", "merge"], ["Squash", "squash"], ["FF", "ff"]]) {
          const btn = document.createElement("button");
          btn.type = "button";
          btn.textContent = label;
          btn.addEventListener("click", async () => {
            try {
              const resp = await request(`/v1/sessions/${encodeURIComponent(id)}/children/${encodeURIComponent(child.id)}/merge`, {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ strategy }),
              });
              const payload = await resp.json();
              el("status").textContent = payload.summary || ("Merged " + child.worktree.branch);
              await refreshActivity();
            } catch (err) {
              el("status").textContent = err.message;
            }
          });
          row.append(" ", btn);
        }

        const dropBtn = document.createElement("button");
        dropBtn.type = "button";
        dropBtn.textContent = "Drop";
        let forceDrop = false;
        dropBtn.addEventListener("click", async () => {
          try {
            const q = forceDrop ? "?force=true" : "";
            const resp = await request(`/v1/sessions/${encodeURIComponent(id)}/children/${encodeURIComponent(child.id)}${q}`, {
              method: "DELETE",
            });
            const payload = await resp.json();
            el("status").textContent = payload.summary || "Dropped worktree.";
            await refreshActivity();
          } catch (err) {
            forceDrop = true;
            dropBtn.textContent = "Force drop";
            el("status").textContent = err.message + " (click Force drop to discard)";
          }
        });
        row.append(" ", dropBtn, diffPre);
      }
    });
    let mockupEntries = Array.isArray(data.mockup_previews) ? data.mockup_previews : [];
    try {
      const mResp = await request("/v1/specs/mockups");
      const mData = await mResp.json();
      if (Array.isArray(mData.specs) && mData.specs.length) mockupEntries = mData.specs;
    } catch { /* fall back to running activity previews */ }
    renderActivityGroup(target, "Interactive mockups", mockupEntries, (row, item) => {
      const label = (item.slug || "spec") + (item.approved ? " (approved)" : " (draft)");
      if (typeof item.url === "string" && item.url.startsWith("http://127.0.0.1:")) {
        const link = document.createElement("a");
        link.href = item.url;
        link.target = "_blank";
        link.rel = "noopener noreferrer";
        link.textContent = label + " — open preview";
        row.append(link);
      } else {
        const span = document.createElement("span");
        span.textContent = label;
        const launch = document.createElement("button");
        launch.type = "button";
        launch.textContent = "Launch preview";
        launch.addEventListener("click", async () => {
          try {
            const resp = await request("/v1/specs/mockups/preview", {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ slug: item.slug }),
            });
            const opened = await resp.json();
            if (typeof opened.url === "string" && opened.url.startsWith("http://127.0.0.1:")) {
              window.open(opened.url, "_blank", "noopener,noreferrer");
            }
            await refreshActivity();
          } catch (err) {
            el("status").textContent = err.message;
          }
        });
        row.append(span, " ", launch);
      }
      if (Array.isArray(item.files) && item.files.length) {
        row.append(" · " + item.files.join(", "));
      }
    });
    renderActivityGroup(target, "Workflow runs", data.workflows, (row, run) => renderWorkflow(row, run, expanded));
    try {
      const oResp = await request(`/v1/sessions/${encodeURIComponent(id)}/outline`);
      const oData = await oResp.json();
      renderActivityGroup(target, "Turn outline", oData.turns, (row, turn) => {
        const preview = turn.user_preview || "(empty)";
        row.textContent = `#${turn.turn} · ${turn.tool_calls || 0} calls` +
          (turn.tool_errors ? ` (${turn.tool_errors} err)` : "") + ` · ${preview}`;
      });
    } catch { /* outline unavailable on standalone test doubles */ }
    try {
      const sResp = await request("/v1/superagent/attention");
      const sData = await sResp.json();
      renderActivityGroup(target, "Superagent attention", sData.items, (row, item) => {
        row.textContent = [item.title || item.summary || item.id, item.status || item.priority].filter(Boolean).join(" · ");
      });
    } catch { /* superagent queue unavailable when disabled */ }
    if (!target.childElementCount) target.textContent = "No recorded activity for this session.";
    syncReminderControls();
  } catch (error) {
    if (id === current && attempt === activityRequest) target.textContent = error.message;
  }
}
el("session-activity").addEventListener("toggle", () => {
  if (el("session-activity").open) refreshActivity();
});
el("refresh-activity").addEventListener("click", refreshActivity);
if (el("export-session")) {
  el("export-session").addEventListener("click", async () => {
    if (!current || busy) return;
    const btn = el("export-session");
    btn.disabled = true;
    try {
      const resp = await request(`/v1/sessions/${encodeURIComponent(current)}/export`);
      const blob = await resp.blob();
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = `session-${current}.zip`;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      el("status").textContent = "Exported session archive.";
    } catch (err) {
      el("status").textContent = err.message;
    } finally {
      btn.disabled = busy;
    }
  });
}
el("new-reminder").addEventListener("click", () => openReminder());
el("cancel-reminder").addEventListener("click", closeReminder);
el("reminder-form").addEventListener("submit", event => {
  event.preventDefault();
  if (!reminderEdit) return;
  const {session, item} = reminderEdit;
  const input = {prompt: el("reminder-prompt").value, due_at: new Date(el("reminder-due").value).toISOString()};
  const interval = el("reminder-interval").value.trim();
  if (!item && interval) input.interval = interval;
  writeReminder(session, item, item ? "PATCH" : "POST", input);
});

function setBusy(value) {
  busy = value;
  syncReminderControls();
  for (const id of ["new-chat", "disconnect", "show-plugins", "earlier", "send", "prompt", "cwd", "model", "agent"]) el(id).disabled = value;
  for (const button of el("sessions").querySelectorAll("button")) button.disabled = value;
  el("stop").hidden = !generation;
  el("send").hidden = Boolean(generation);
  el("chat").setAttribute("aria-busy", String(value));
  el("images").disabled = value;
  for (const button of el("selected-images").querySelectorAll("button")) button.disabled = value;
}

function drawSessions() {
  setTerminalSession(current, request);
  if (el("export-session")) el("export-session").hidden = !current;
  if (activitySession !== current) {
    activitySession = current;
    el("activity-list").replaceChildren();
    closeReminder();
    el("reminder-status").textContent = "";
    el("new-reminder").hidden = true;
  }
  el("session-activity").hidden = !current;
  if (!current) el("activity-list").replaceChildren();
  if (current && el("session-activity").open) refreshActivity();

  const nav = el("sessions");
  nav.replaceChildren();
  if (!sessions.length) {
    nav.textContent = "No saved sessions";
    return;
  }
  for (const session of sessions) {
    const button = document.createElement("button");
    button.className = "session";
    button.disabled = busy;
    button.setAttribute("aria-current", String(session.id === current));
    const name = document.createElement("span");
    const label = session.name || session.preview || session.id;
    name.textContent = session.parent_session_id ? "↳ " + label : label;
    if (session.parent_session_id) {
      button.title = "Child of " + session.parent_session_id;
    }
    const time = document.createElement("small");
    time.textContent = new Date(session.updated_at).toLocaleDateString();
    button.append(name, time);
    button.addEventListener("click", () => openSession(session));
    nav.append(button);
  }
}

function makeMessage(role, content) {
  const article = document.createElement("article");
  if (role === "user") article.className = "user";
  const speaker = document.createElement("span");
  speaker.className = "speaker";
  speaker.textContent = ({ user: "You", assistant: "Reflect", system: "System", tool: "Tool" })[role] || role;
  const body = document.createElement("div");
  body.className = "content";
  body.textContent = content;
  article.append(speaker, body);
  return article;
}

function scrollEnd() { el("timeline").scrollTop = el("timeline").scrollHeight; }

function fresh() {
  releaseImages(el("messages"));
  uploads = [];
  drawUploads();
  current = "";
  offset = 0;
  el("title").textContent = "New session";
  el("metadata").textContent = "";
  el("status").textContent = "";
  el("messages").replaceChildren();
  el("earlier").hidden = true;
  el("session-options").hidden = false;
  el("session-options").open = false;
  for (const id of ["cwd", "model", "agent"]) el(id).value = "";
  el("prompt").value = "";
  drawSessions();
}

function renderPage(page, sessionID) {
  const rows = document.createDocumentFragment();
  for (const [i, message] of page.data.entries()) {
    let content = message.content || "";
    for (const payload of [message.tool_use, message.tool_results]) {
      if (payload) content += (content ? "\n" : "") + JSON.stringify(payload, null, 2);
    }
    const row = makeMessage(message.role, content);
    for (const index of message.images || []) {
      const button = document.createElement("button");
      button.type = "button";
      button.textContent = "Preview image " + (index + 1);
      button.addEventListener("click", async () => {
        button.disabled = true;
        try {
          const link = "/web/sessions/" + encodeURIComponent(sessionID) + "/messages/" + (page.offset + i) + "/images/" + index;
          const response = await request(link);
          const blob = await response.blob();
          if (button.isConnected) button.replaceWith(previewFile(blob, "Attached image " + (index + 1)));
        } catch (error) { el("status").textContent = error.message; button.disabled = false; }
      });
      row.append(button);
    }
    rows.append(row);
  }
  return rows;
}

async function messagesPage(id, start, limit) {
  return (await request("/v1/sessions/" + encodeURIComponent(id) +
    "/messages?offset=" + start + "&limit=" + limit)).json();
}

async function openSession(summary) {
  if (busy) return;
  setBusy(true);
  el("status").textContent = "Loading session…";
  try {
    const detail = await (await request("/v1/sessions/" + encodeURIComponent(summary.id))).json();
    const start = Math.max(0, detail.message_count - 50);
    const page = await messagesPage(summary.id, start, 50);
    releaseImages(el("messages"));
    el("messages").replaceChildren(renderPage(page, summary.id));
    uploads = [];
    drawUploads();
    current = summary.id;
    offset = start;
    el("title").textContent = detail.name || summary.name || summary.preview || "Saved session";
    el("metadata").textContent = [
      detail.parent_session_id ? "child of " + detail.parent_session_id : "",
      detail.branch_summary,
      detail.provider,
      detail.model,
      detail.agent,
      detail.cwd,
    ].filter(Boolean).join(" · ");
    el("earlier").hidden = !offset;
    el("session-options").hidden = true;
    el("status").textContent = "";
    el("prompt").value = "";
    drawSessions();
    scrollEnd();
  } catch (error) { el("status").textContent = error.message; }
  finally { setBusy(false); }
}

el("earlier").addEventListener("click", async () => {
  if (busy || !offset) return;
  setBusy(true);
  try {
    const start = Math.max(0, offset - 50);
    const page = await messagesPage(current, start, offset - start);
    const timeline = el("timeline");
    const oldHeight = timeline.scrollHeight;
    el("messages").prepend(renderPage(page, current));
    offset = start;
    el("earlier").hidden = !offset;
    timeline.scrollTop += timeline.scrollHeight - oldHeight;
    el("status").textContent = "";
  } catch (error) { el("status").textContent = error.message; }
  finally { setBusy(false); }
});

// Daemon content events carry raw data lines; interactive events carry JSON.
// Keep incomplete lines across network chunks, including split UTF-8 and CRLF.
async function readStream(response, onContent, onEvent) {
  if (!response.body) throw new Error("Browser streaming unavailable");
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let pending = "", type = "message", data = [];
  try {
    for (;;) {
      const { value, done } = await reader.read();
      pending += decoder.decode(value, { stream: !done });
      let end;
      while ((end = pending.indexOf("\n")) !== -1) {
        const line = pending.slice(0, end).replace(/\r$/, "");
        pending = pending.slice(end + 1);
        if (!line) {
          const text = data.join("\n");
          if (type === "error") throw new Error(text || "Generation failed");
          if (type === "done") return JSON.parse(text);
          if (type === "message" && data.length) onContent(text);
          else if (["interaction", "interaction.closed", "status"].includes(type)) onEvent(type, JSON.parse(text));
          type = "message";
          data = [];
        } else if (line.startsWith("event:")) type = line.slice(6).trim();
        else if (line.startsWith("data:")) data.push(line.slice(5).replace(/^ /, ""));
      }
      if (done) throw new Error("Connection closed before the response finished");
    }
  } finally { reader.releaseLock(); }
}

function handleEvent(type, data) {
  if (type === "status") { el("status").textContent = data; return; }
  const elementID = "request-" + data.id;
  if (type === "interaction.closed") { el(elementID)?.remove(); return; }
  if (data.session_id !== current || el(elementID)) return;
  const card = document.createElement("form");
  card.id = elementID;
  card.addEventListener("submit", event => event.preventDefault());
  const heading = document.createElement("h2");
  card.append(heading);
  const feedback = document.createElement("p");
  feedback.setAttribute("role", "status");
  function action(label, answer) {
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = label;
    button.addEventListener("click", async () => {
      const body = answer();
      const controls = card.querySelectorAll("button,input");
      for (const control of controls) control.disabled = true;
      try {
        await request("/web/sessions/" + encodeURIComponent(data.session_id) + "/interactions/" + encodeURIComponent(data.id), {
          method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
        card.remove();
      } catch (error) {
        feedback.textContent = error.message;
        for (const control of controls) control.disabled = false;
      }
    });
    card.append(button);
  }
  if (data.permission) {
    heading.textContent = "Allow " + data.permission.tool_name + " for this call?";
    const details = document.createElement("pre");
    details.textContent = [data.permission.summary, data.permission.identity]
      .filter((value, index, values) => value && values.indexOf(value) === index).join("\n");
    card.append(details);
    action("Deny", () => ({ allow: false }));
    action("Allow once", () => ({ allow: true }));
  } else if (data.question) {
    const q = data.question;
    heading.textContent = q.question;
    const choices = [];
    for (const option of q.options || []) {
      const label = document.createElement("label");
      const input = document.createElement("input");
      input.type = q.multi_select ? "checkbox" : "radio";
      input.name = "choice";
      label.append(input, document.createTextNode(option));
      choices.push(input);
      card.append(label);
    }
    let text;
    if (!choices.length || q.other !== false) {
      const label = document.createElement("label");
      label.textContent = choices.length ? "Other answer" : "Your answer";
      text = document.createElement("input");
      label.append(text);
      card.append(label);
      if (!q.multi_select) {
        text.addEventListener("input", () => { if (text.value) choices.forEach(choice => { choice.checked = false; }); });
        choices.forEach(choice => choice.addEventListener("change", () => { text.value = ""; }));
      }
    }
    action("Submit answer", () => ({ selected: choices.flatMap((choice, i) => choice.checked ? [i] : []), text: text?.value || "" }));
    action("Dismiss", () => ({ dismiss: true }));
  } else return;
  card.append(feedback);
  el("interactions").append(card);
  el("status").textContent = "Waiting for your answer";
}

el("composer").addEventListener("submit", async event => {
  event.preventDefault();
  const prompt = el("prompt").value;
  if (busy || (!prompt.trim() && !uploads.length)) return;
  const prior = current;
  const settings = {};
  if (!prior) {
    for (const id of ["cwd", "model", "agent"]) {
      const value = el(id).value.trim();
      if (value) settings[id] = value;
    }
  }
  generation = new AbortController();
  setBusy(true);
  el("status").textContent = "Waiting for Reflect…";
  const transcript = el("messages");
  const user = makeMessage("user", prompt);
  for (const file of uploads) user.append(previewFile(file, file.name));
  transcript.append(user);
  scrollEnd();
  let accepted = false;
  let answer;
  try {
    const images = await Promise.all(uploads.map(encodeFile));
    const response = await request("/v1/chat", { method: "POST", signal: generation.signal,
      headers: { "Content-Type": images.length ? "application/vnd.reflect.image-chat+json" : "application/json", "Accept": "text/event-stream", "X-Reflect-Interactive": "1" },
      body: JSON.stringify({ prompt, session_id: prior || undefined, images: images.length ? images : undefined, ...settings }) });
    accepted = true;
    uploads = [];
    drawUploads();
    current = response.headers.get("X-Reflect-Session-ID") || prior;
    setTerminalSession(current, request);
    el("prompt").value = "";
    el("status").textContent = "Responding…";
    if (!prior) {
      el("title").textContent = prompt.trim().slice(0, 80) || "Image session";
      el("metadata").textContent = [settings.model, settings.agent, settings.cwd].filter(Boolean).join(" · ");
      el("session-options").hidden = true;
    }
    answer = makeMessage("assistant", "");
    transcript.append(answer);
    const output = answer.lastElementChild.appendChild(document.createTextNode(""));
    const done = await readStream(response, chunk => {
      const timeline = el("timeline");
      const atEnd = timeline.scrollHeight - timeline.scrollTop - timeline.clientHeight < 120;
      output.appendData(chunk);
      if (atEnd) scrollEnd();
    }, handleEvent);
    current = done.session_id;
    el("status").textContent = done.tokens_in + " tokens in · " + done.tokens_out + " tokens out";
  } catch (error) {
    el("status").textContent = error.name === "AbortError" ? "Generation stopped" : error.message;
    if (!accepted) { releaseImages(user); user.remove(); }
    if (answer && !answer.lastElementChild.textContent) answer.remove();
  } finally {
    el("interactions").replaceChildren();
    if (accepted && current) {
      const known = sessions.find(session => session.id === current);
      sessions = [{ ...known, id: current, preview: known?.preview || prompt.trim().slice(0, 80),
        updated_at: new Date().toISOString() }, ...sessions.filter(session => session.id !== current)];
      drawSessions();
    }
    generation = undefined;
    setBusy(false);
    el("prompt").focus();
  }
});

el("prompt").addEventListener("keydown", event => {
  if (event.key === "Enter" && (event.ctrlKey || event.metaKey)) el("composer").requestSubmit();
});
el("stop").addEventListener("click", () => generation?.abort());
el("new-chat").addEventListener("click", () => { fresh(); el("prompt").focus(); });

let bindings = [];
let inventoryRequest;
function drawBindings() {
  const list = el("binding-rows");
  list.replaceChildren();
  if (!el("bindings").open) return;
  const filter = el("filter-bindings").value.trim().toLowerCase();
  for (const {slot, plugin} of bindings) {
    if (!(slot + " " + plugin).toLowerCase().includes(filter)) continue;
    const row = document.createElement("li");
    const id = document.createElement("span");
    id.textContent = slot;
    const provider = document.createElement("code");
    provider.textContent = plugin;
    row.append(id, provider);
    list.append(row);
  }
}

function drawPackage(pkg) {
  const section = document.createElement("section");
  const name = document.createElement("h3");
  name.textContent = pkg.name;
  const metadata = document.createElement("small");
  metadata.textContent = [pkg.version, pkg.scope].join(" · ");
  section.append(name, metadata);
  for (const card of pkg.cards || []) {
    const title = document.createElement("h4");
    title.textContent = card.title;
    section.append(title);
    if (card.body) {
      const body = document.createElement("p");
      body.textContent = card.body;
      section.append(body);
    }
    if (card.draft) {
      const draft = document.createElement("button");
      draft.textContent = "Add to draft";
      draft.addEventListener("click", () => {
        el("prompt").value += (el("prompt").value ? "\n\n" : "") + card.draft;
        el("plugins").close();
        el("prompt").focus();
      });
      section.append(draft);
    }
  }
  return section;
}

el("filter-bindings").addEventListener("input", drawBindings);
el("bindings").addEventListener("toggle", drawBindings);
el("close-plugins").addEventListener("click", () => el("plugins").close());
el("plugins").addEventListener("close", () => {
  if (!el("plugins").open) inventoryRequest?.abort();
});
el("show-plugins").addEventListener("click", async () => {
  const modal = el("plugins");
  inventoryRequest?.abort();
  const load = new AbortController();
  inventoryRequest = load;
  modal.showModal();
  bindings = [];
  el("bindings").hidden = true;
  el("bindings").open = false;
  el("filter-bindings").value = "";
  el("package-cards").replaceChildren();
  el("plugins-status").textContent = "Loading active plugins…";
  try {
    const inventory = await (await request("/web/plugins", { signal: load.signal })).json();
    if (!modal.open || load.signal.aborted) return;
    bindings = inventory.bindings || [];
    const packages = inventory.packages || [];
    el("plugins-status").textContent = "Profile " + inventory.profile + " · " + packages.length + (packages.length === 1 ? " active package" : " active packages");
    const cards = document.createDocumentFragment();
    for (const pkg of packages) cards.append(drawPackage(pkg));
    el("package-cards").replaceChildren(cards);
    el("bindings-title").textContent = "Active bindings (" + bindings.length + ")";
    el("bindings").hidden = false;
  } catch (error) { if (!load.signal.aborted) el("plugins-status").textContent = error.message; }
});

async function connect(candidate) {
  key = candidate;
  el("login-status").textContent = "Connecting…";
  try {
    sessions = await (await request("/v1/sessions?scope=saved")).json();
    remember(candidate);
    el("key").value = "";
    el("connect").hidden = true;
    el("workspace").hidden = false;
    fresh();
    el("prompt").focus();
    el("login-status").textContent = "";
    try {
      const preview = await (await request("/web/document-preview")).json();
      el("open-document-preview").hidden = !preview.enabled;
    } catch { el("open-document-preview").hidden = true; }
    try {
      imagePolicy = await (await request("/web/image-policy")).json();
      el("images").accept = (imagePolicy.media_types || []).join(",");
      el("image-tools").hidden = !imagePolicy.enabled;
    } catch { imagePolicy = undefined; el("image-tools").hidden = true; }
    try {
      await request("/v1/ready");
      el("readiness").textContent = "";
    } catch (error) { el("readiness").textContent = "Model unavailable · " + error.message; }
  } catch (error) { remember(""); el("login-status").textContent = error.message; }
}

el("login").addEventListener("submit", async event => {
  event.preventDefault();
  const button = el("login").querySelector("button");
  button.disabled = true;
  try { await connect(el("key").value.trim()); }
  finally { button.disabled = false; }
});

el("disconnect").addEventListener("click", () => {
  remember("");
  sessions = [];
  fresh();
  el("workspace").hidden = true;
  el("connect").hidden = false;
  el("key").focus();
});

async function boot() {
  const code = new URLSearchParams(location.hash.slice(1)).get("pair");
  if (location.hash) history.replaceState(null, "", location.pathname);
  if (code) {
    try {
      key = code;
      const paired = await (await request("/web/pair", { method: "POST" })).json();
      await connect(paired.key);
    } catch (error) { remember(""); el("login-status").textContent = error.message; }
  } else {
    let saved;
    try { saved = sessionStorage.getItem("reflect-web-key"); } catch { /* Allow manual login. */ }
    if (saved) await connect(saved);
  }
}
boot();

mountDocumentPreview(request);
