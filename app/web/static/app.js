(() => {
  const pane = document.getElementById("pane");
  const log = document.getElementById("log");
  let pressed = false;
  let follow = log !== null;

  const toEnd = () => { if (follow) pane.scrollTop = pane.scrollHeight; };
  // WebKit may run this script before the stylesheet is in, when the pane does not scroll yet
  window.addEventListener("load", toEnd);

  // a link replaced between press and release loses the click, so nothing is swapped while the button
  // is down. A dragged link sends no pointerup, only dragend in WebKit, and a context menu may swallow it.
  document.addEventListener("pointerdown", (e) => { pressed = e.button === 0; });
  for (const name of ["pointerup", "pointercancel", "dragend", "contextmenu"]) {
    document.addEventListener(name, () => { pressed = false; });
  }

  document.addEventListener("htmx:beforeSwap", (e) => {
    if (pressed) {
      e.detail.shouldSwap = false;
      return;
    }
    follow = log !== null && pane.scrollHeight - pane.scrollTop - pane.clientHeight < 40;
  });
  document.addEventListener("htmx:afterSwap", toEnd);

  document.addEventListener("htmx:sendError", () => {
    const state = document.querySelector("#top .state");
    state.className = "state disconnected";
    state.textContent = "Disconnected";
  });
})();
