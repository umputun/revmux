(() => {
  const pane = document.getElementById("pane");
  const log = document.getElementById("log");
  let pressed = false;
  let follow = log !== null;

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
  });
  document.addEventListener("htmx:afterSwap", toEnd);

  document.addEventListener("htmx:sendError", () => {
    const state = document.querySelector("#top .state");
    state.className = "state disconnected";
    state.textContent = "Disconnected";
  });
})();
