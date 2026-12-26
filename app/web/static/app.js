(() => {
  const pane = document.getElementById("pane");
  const log = document.getElementById("log");
  let pressed = false;
  let follow = log !== null;
  let open = [];
  let scrolled = [];
  let tabsLeft = 0;

  const toEnd = () => { if (follow) pane.scrollTop = pane.scrollHeight; };
  // WebKit may run this script before the stylesheet is in, when the pane does not scroll yet
  window.addEventListener("load", toEnd);

  // a link replaced between press and release loses the click, so an answer that comes while the button
  // is down is dropped, a reload as well as a swap, and the next poll asks again. A dragged link sends no
  // pointerup, only dragend in WebKit, and a context menu may swallow it.
  document.addEventListener("pointerdown", (e) => { pressed = e.button === 0; });
  for (const name of ["pointerup", "pointercancel", "dragend", "contextmenu"]) {
    document.addEventListener(name, () => { pressed = false; });
  }

  document.addEventListener("htmx:beforeOnLoad", (e) => { if (pressed) e.preventDefault(); });

  document.addEventListener("htmx:beforeSwap", () => {
    follow = log !== null && pane.scrollHeight - pane.scrollTop - pane.clientHeight < 40;
    open = [...document.querySelectorAll("#lanes details[open]")].map((d) => d.id);
    tabsLeft = document.getElementById("tabs").scrollLeft;
    scrolled = [...document.querySelectorAll("#lanes .body")].flatMap((body) => {
      const top = body.getBoundingClientRect().top;
      const read = [...body.querySelectorAll(".now details[open] > pre, .past > li")].find((el) => {
        const box = el.getBoundingClientRect();
        return box.top < top && box.bottom > top;
      });
      return read ? [{ body, read, y: read.getBoundingClientRect().top }] : [];
    });
  });
  document.addEventListener("htmx:afterSwap", () => {
    toEnd();
    // a list of commands stays open when its note is drawn again or moves down into the history, and what
    // is read at the top edge of a column stays there
    for (const id of open) document.getElementById(id)?.setAttribute("open", "");
    document.getElementById("tabs").scrollLeft = tabsLeft;
    for (const { body, read, y } of scrolled) {
      const el = read.isConnected ? read : document.getElementById(read.parentElement.id)?.querySelector("pre");
      if (el) body.scrollTop += el.getBoundingClientRect().top - y;
    }
  });

  document.addEventListener("htmx:sendError", () => {
    const state = document.querySelector("#top .state");
    state.className = "state disconnected";
    state.textContent = "Disconnected";
  });

  const rows = [...document.querySelectorAll("a.row")];
  const reader = document.querySelector(".reader");
  const show = () => {
    const row = rows.find((r) => r.hash === location.hash) ?? rows[0];
    for (const r of rows) {
      if (r === row) r.setAttribute("aria-current", "true");
      else r.removeAttribute("aria-current");
      document.getElementById(r.hash.slice(1)).hidden = r !== row;
    }
    row.scrollIntoView({ block: "nearest" });
    reader.scrollTop = 0;
  };
  if (rows.length > 0) {
    show();
    window.addEventListener("hashchange", show);
    document.addEventListener("keydown", (e) => {
      const step = { j: 1, k: -1, ArrowDown: 1, ArrowUp: -1 }[e.key];
      if (!step || e.metaKey || e.ctrlKey || e.altKey) return;
      // the arrows scroll a reader that was clicked into
      if (e.key.startsWith("Arrow") && document.activeElement === reader) return;
      e.preventDefault();
      const next = rows[rows.findIndex((r) => r.hasAttribute("aria-current")) + step];
      if (next) location.replace(next.hash);
    });
    reader.addEventListener("click", async (e) => {
      const button = e.target.closest("[data-copy]");
      if (!button) return;
      await navigator.clipboard.writeText(button.dataset.copy);
      button.textContent = "Copied";
      setTimeout(() => { button.textContent = "Copy path"; }, 1500);
    });
  }
})();
