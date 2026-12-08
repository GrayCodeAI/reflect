const element = id => document.getElementById(id);
let session = "";
let call;
let version = 0;

export function setTerminalSession(id, request) {
  call = request;
  if (session === id) return;
  session = id;
  version++;
  element("session-terminals").open = false;
  element("session-terminals").hidden = !id;
  element("terminal-picker").hidden = true;
  element("selected-terminal").replaceChildren();
  clearTranscript();
}

function clearTranscript() {
  element("terminal-output").hidden = true;
  element("terminal-output").textContent = "";
  element("terminal-status").textContent = "";
}

async function showTranscript() {
  const id = element("selected-terminal").value;
  const attempt = ++version;
  clearTranscript();
  if (!session || !id) return;
  element("terminal-status").textContent = "Reading terminal output…";
  try {
    const path = "/web/sessions/" + encodeURIComponent(session) + "/terminals/" + encodeURIComponent(id);
    const result = await (await call(path)).json();
    if (attempt !== version) return;
    const state = result.alive ? "Running" : "Exited (" + result.exit_code + ")";
    element("terminal-status").textContent = state + (result.truncated ? " · Showing the last " + (result.limit / 1024) + " KiB." : "");
    element("terminal-output").textContent = result.output || "No output yet.";
    element("terminal-output").hidden = false;
  } catch (error) {
    if (attempt === version) element("terminal-status").textContent = error.message;
  }
}

async function refreshTerminals() {
  const attempt = ++version;
  const select = element("selected-terminal");
  const selected = select.value;
  clearTranscript();
  if (!session) return;
  element("terminal-picker").hidden = true;
  element("terminal-status").textContent = "Loading terminals…";
  try {
    const result = await (await call("/web/sessions/" + encodeURIComponent(session) + "/terminals")).json();
    if (attempt !== version) return;
    select.replaceChildren();
    if (!result.enabled || !result.terminals?.length) {
      element("terminal-status").textContent = result.enabled ? "No terminals for this session in this daemon." : "Terminal inspection is disabled by the current profile.";
      return;
    }
    const placeholder = document.createElement("option");
    placeholder.textContent = "Choose a terminal";
    placeholder.value = "";
    select.append(placeholder);
    for (const [i, terminal] of result.terminals.entries()) {
      const option = document.createElement("option");
      option.value = terminal.id;
      option.textContent = "Terminal " + (i + 1) + " · " + new Date(terminal.created_at).toLocaleTimeString() +
        " · " + (terminal.alive ? "Running" : "Exited (" + terminal.exit_code + ")");
      select.append(option);
    }
    element("terminal-picker").hidden = false;
    select.value = selected;
    await showTranscript();
  } catch (error) {
    if (attempt === version) element("terminal-status").textContent = error.message;
  }
}

element("session-terminals").addEventListener("toggle", () => {
  if (element("session-terminals").open) refreshTerminals();
  else { version++; clearTranscript(); }
});
element("refresh-terminals").addEventListener("click", refreshTerminals);
element("selected-terminal").addEventListener("change", showTranscript);
