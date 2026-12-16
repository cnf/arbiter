// overviewLive.js refreshes the Overview's KPI strip and quota card while the
// page shows a single window running to now (#113). Every 60s on a visible
// tab it sends the request id and quota generation the strips were rendered
// at; the server answers 204 unless something new landed, and then returns
// only the strip that changed. The routing-flow diagram is never touched: it
// is the heaviest query on the page, and replacing it would close an open
// node drawer.
//
// Same rules as laneLive.js and shell.js: no polling on a hidden tab (one
// check on return), and stop after a few consecutive failures.
(function () {
  "use strict";

  var POLL_MS = 60000;
  var MAX_FAILURES = 3;

  function setup(root) {
    var src = root.getAttribute("data-live-src");
    if (!src) {
      return;
    }
    var timer = null;
    var inFlight = false;
    var failures = 0;

    function check() {
      if (inFlight || failures >= MAX_FAILURES || document.hidden) {
        return;
      }
      inFlight = true;
      var url =
        src +
        "&req=" + encodeURIComponent(root.getAttribute("data-live-req") || "") +
        "&quota=" + encodeURIComponent(root.getAttribute("data-live-quota") || "");
      fetch(url, { headers: { Accept: "application/json" }, cache: "no-store" })
        .then(function (res) {
          if (res.status === 204) {
            return null;
          }
          if (!res.ok) {
            throw new Error("HTTP " + res.status);
          }
          return res.json();
        })
        .then(function (p) {
          inFlight = false;
          failures = 0;
          if (p) {
            apply(p);
          }
        })
        .catch(function () {
          inFlight = false;
          failures++;
          if (failures >= MAX_FAILURES) {
            stop();
          }
        });
    }

    function apply(p) {
      if (typeof p.kpis === "string") {
        var kpis = document.getElementById("overview-kpis");
        if (kpis) {
          kpis.innerHTML = p.kpis;
        }
      }
      if (typeof p.quota_html === "string") {
        var quota = document.getElementById("overview-quota");
        if (quota) {
          quota.innerHTML = p.quota_html;
        }
      }
      if (p.nav_cost) {
        var stat = document.querySelector('[data-nav-stat="overview"]');
        if (stat) {
          var unit = stat.querySelector(".u");
          stat.textContent = p.nav_cost;
          if (unit) {
            stat.appendChild(unit);
          }
        }
      }
      root.setAttribute("data-live-req", String(p.req));
      root.setAttribute("data-live-quota", String(p.quota));
    }

    function start() {
      if (!timer) {
        timer = window.setInterval(check, POLL_MS);
      }
    }

    function stop() {
      if (timer) {
        window.clearInterval(timer);
        timer = null;
      }
    }

    document.addEventListener("visibilitychange", function () {
      if (document.hidden) {
        stop();
      } else if (failures < MAX_FAILURES) {
        check();
        start();
      }
    });
    start();
  }

  function init() {
    var root = document.querySelector(".overview .page-body[data-live-src]");
    if (root) {
      setup(root);
    }
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
