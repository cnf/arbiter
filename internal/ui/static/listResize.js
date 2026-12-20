// listResize.js — drag the transcript's list/inspector divider (#116).
//
// The width is a CSS custom property (--list-w) on .transcript .body, so the
// grid stays the one source of layout; this script only moves that value and
// remembers it across visits. Double-click the divider to go back to the
// stylesheet's default.
(function () {
  "use strict";

  var KEY = "arbiter.transcript.listWidth";
  var MIN = 260;     // below this the row summaries are nothing but ellipsis
  var MAX_FRAC = 0.7; // leave the inspector at least 30% of the body

  function clamp(px, body) {
    var max = Math.max(MIN, body.clientWidth * MAX_FRAC);
    return Math.round(Math.min(Math.max(px, MIN), max));
  }

  function init(root) {
    var handle = root.querySelector ? root.querySelector("#list-resize") : null;
    if (!handle || handle.dataset.wired) { return; }
    handle.dataset.wired = "1";
    var body = handle.closest(".body");
    var pane = body && body.querySelector(".list-pane");
    if (!body || !pane) { return; }

    var stored = null;
    try { stored = window.localStorage.getItem(KEY); } catch (err) { /* private mode */ }
    if (stored && !isNaN(parseInt(stored, 10))) {
      body.style.setProperty("--list-w", clamp(parseInt(stored, 10), body) + "px");
    }

    handle.addEventListener("pointerdown", function (ev) {
      if (ev.button !== 0) { return; }
      ev.preventDefault();
      var startX = ev.clientX;
      var startW = pane.getBoundingClientRect().width;
      handle.setPointerCapture(ev.pointerId);
      body.classList.add("resizing");

      function move(e) {
        body.style.setProperty("--list-w", clamp(startW + e.clientX - startX, body) + "px");
      }
      function up(e) {
        handle.releasePointerCapture(e.pointerId);
        handle.removeEventListener("pointermove", move);
        handle.removeEventListener("pointerup", up);
        handle.removeEventListener("pointercancel", up);
        body.classList.remove("resizing");
        var w = parseInt(body.style.getPropertyValue("--list-w"), 10);
        if (!isNaN(w)) {
          try { window.localStorage.setItem(KEY, String(w)); } catch (err) { /* ignore */ }
        }
      }
      handle.addEventListener("pointermove", move);
      handle.addEventListener("pointerup", up);
      handle.addEventListener("pointercancel", up);
    });

    handle.addEventListener("dblclick", function () {
      body.style.removeProperty("--list-w");
      try { window.localStorage.removeItem(KEY); } catch (err) { /* ignore */ }
    });
  }

  document.addEventListener("DOMContentLoaded", function () { init(document); });
  // session-turns is also an htmx fragment (the page re-requested in place).
  document.addEventListener("htmx:afterSwap", function (e) { init(e.target); });
})();
