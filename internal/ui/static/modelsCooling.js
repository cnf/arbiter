// modelsCooling.js marks the Models page's "cooling until" marker as over once
// the provider's cooldown has ended (#134). The marker is rendered server-side
// on page load; a cooldown is short-lived (a 429 backoff is often seconds, a
// long one an upstream's own Retry-After), so a page left open would otherwise
// keep claiming a provider is cooling long after it stopped. The marker carries
// its own deadline in data-expires (RFC3339 UTC), so this needs no query:
// compare it to the clock, add the expired class, and say it ended. A reload
// renders the marker only while the provider is still cooling. The budget
// marker (#14) uses the same class and deadline attribute.
(function () {
  "use strict";

  function expire() {
    var marks = document.querySelectorAll(".models-cooling[data-expires]");
    var now = Date.now();
    for (var i = 0; i < marks.length; i++) {
      var at = Date.parse(marks[i].getAttribute("data-expires"));
      if (!isNaN(at) && at <= now) {
        marks[i].classList.add("expired");
        marks[i].removeAttribute("data-expires");
        marks[i].appendChild(document.createTextNode(" (ended)"));
        marks[i].title = "this has ended; reload for the current status";
      }
    }
  }

  // Expire at load (for a page rendered just before the deadline), then arm one
  // timer per still-live marker so the page corrects itself while it sits open.
  function arm() {
    expire();
    var marks = document.querySelectorAll(".models-cooling[data-expires]");
    for (var i = 0; i < marks.length; i++) {
      var at = Date.parse(marks[i].getAttribute("data-expires"));
      if (isNaN(at)) {
        continue;
      }
      var delay = at - Date.now();
      // setTimeout clamps anything over ~24 days; a cooldown is never that long.
      if (delay > 0 && delay < 2147483647) {
        window.setTimeout(expire, delay + 50);
      }
    }
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", arm);
  } else {
    arm();
  }
})();
