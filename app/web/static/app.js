(() => {
  const review = document.getElementById("review");
  const log = document.getElementById("log");
  let pressed = false;
  let open = [];
  let doc = null;
  let places = [];

  // the page has two scrolling parts side by side, and is one long page when narrow
  const parts = () => getComputedStyle(review).overflowY === "auto"
    ? [[review, ".item, .row"], [log, "#log > li"]]
    : [[document.scrollingElement, ".item, .row, #log > li"]];

  // a control replaced between press and release loses the click, so an answer that comes while the button
  // is down is dropped, and the next poll asks again. A dragged element sends no pointerup, only dragend in
  // WebKit, and a context menu may swallow it.
  document.addEventListener("pointerdown", (e) => { pressed = e.button === 0; });
  for (const name of ["pointerup", "pointercancel", "dragend", "contextmenu"]) {
    document.addEventListener(name, () => { pressed = false; });
  }
  document.addEventListener("htmx:beforeOnLoad", (e) => { if (pressed) e.preventDefault(); });

  // what a swap would lose: the open findings, the open document, and the place read in each part that
  // scrolls. A part at its top stays there, so new lines show. A row holds the place only when nothing else
  // is in view, since rows fold away when their step ends.
  document.addEventListener("htmx:beforeSwap", () => {
    open = [...document.querySelectorAll("#list details[open]")].map((d) => d.id);
    doc = document.querySelector(".document:popover-open");
    doc &&= { at: doc, y: doc.querySelector(".prose").scrollTop };
    places = parts().map(([box, inside]) => {
      if (box.scrollTop <= 0) return null;
      const shown = [...document.querySelectorAll(inside)].filter((el) => {
        const at = el.getBoundingClientRect();
        return at.bottom > 0 && at.top < innerHeight;
      });
      const at = shown.find((el) => el.open) ?? shown.find((el) => !el.matches(".row")) ?? shown[0];
      return at && { box, at, y: at.getBoundingClientRect().top };
    });
  });
  document.addEventListener("htmx:afterSwap", () => {
    for (const id of open) document.getElementById(id)?.setAttribute("open", "");
    const drawn = doc && !doc.at.isConnected && document.getElementById(doc.at.id);
    if (drawn) {
      drawn.showPopover();
      drawn.querySelector(".prose").scrollTop = doc.y;
    }
    for (const place of places) {
      const at = place && (document.getElementById(place.at.id) ?? place.at);
      if (at?.checkVisibility()) place.box.scrollTop += Math.round(at.getBoundingClientRect().top - place.y);
    }
  });

  document.addEventListener("htmx:sendError", () => {
    const state = document.querySelector("#top .state");
    state.className = "state disconnected";
    state.textContent = "Disconnected";
  });

  review.addEventListener("click", async (e) => {
    const button = e.target.closest("[data-copy]");
    if (!button) return;
    await navigator.clipboard.writeText(button.dataset.copy);
    button.textContent = "Copied";
    setTimeout(() => { button.textContent = "Copy path"; }, 1500);
  });
})();
