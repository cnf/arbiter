// shell.js keeps the page chrome current without a reload (#113): the
// rejected-config banner and the in-memory nav stats (Config, Models, and
// Discovery's unseen count, which the server recounts only on change). It polls
// /admin/ui/shell with the generation the page was rendered at; the server
// answers 204 until a reload (or a rejected one) moves that generation, so an
// idle check is one atomic load server-side and no store query.
//
// Same rules as laneLive.js: no polling on a hidden tab (one check on return
// catches anything that changed meanwhile), and give up after a few
// consecutive failures rather than polling into the void.
//
// On the Sessions page laneLive.js already runs a 5s timer; there this file
// starts no timer of its own. The tail response carries the generation and
// laneLive.js calls ArbiterShell.seen(gen), which fetches only on a change,
// so the page keeps one timer and one request per tick.
(function () {
  "use strict";

  var POLL_MS = 10000;
  var MAX_FAILURES = 3;

  var root = null;
  var timer = null;
  var inFlight = false;
  var failures = 0;

  function check() {
    if (!root || inFlight || failures >= MAX_FAILURES || document.hidden) {
      return;
    }
    inFlight = true;
    var gen = root.getAttribute("data-shell-gen") || "";
    // data-base is admin.base_path (#129): the subpath a reverse proxy serves
    // the UI under, "" at the root.
    var base = document.documentElement.getAttribute("data-base") || "";
    fetch(base + "/admin/ui/shell?gen=" + encodeURIComponent(gen), {
      headers: { Accept: "application/json" },
      cache: "no-store",
    })
      .then(function (res) {
        if (res.status === 204) {
          return null;
        }
        if (!res.ok) {
          throw new Error("HTTP " + res.status);
        }
        return res.json();
      })
      .then(function (payload) {
        inFlight = false;
        failures = 0;
        if (payload) {
          apply(payload);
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
    root.innerHTML = p.banner || "";
    var configStat = document.getElementById("config-stat");
    if (configStat && p.config) {
      configStat.innerHTML = p.config;
    }
    root.setAttribute("data-shell-gen", String(p.gen));
    var stats = p.stats || {};
    Object.keys(stats).forEach(function (key) {
      var stat = document.querySelector('[data-nav-stat="' + key + '"]');
      if (!stat) {
        return;
      }
      // Keep the unit span; replace only the number before it.
      var unit = stat.querySelector(".u");
      stat.textContent = stats[key];
      if (unit) {
        stat.appendChild(unit);
      }
    });
    var attention = p.attention || {};
    Object.keys(attention).forEach(function (key) {
      var stat = document.querySelector('[data-nav-stat="' + key + '"]');
      if (stat) {
        stat.classList.toggle("errval", !!attention[key]);
      }
    });
  }

  function ownsTimer() {
    // laneLive.js drives check() on the Sessions page.
    return !document.getElementById("lane-list");
  }

  function start() {
    if (!timer && ownsTimer()) {
      timer = window.setInterval(check, POLL_MS);
    }
  }

  function stop() {
    if (timer) {
      window.clearInterval(timer);
      timer = null;
    }
  }

  function init() {
    root = document.getElementById("shell-banner");
    if (!root) {
      return;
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

  // seen is laneLive.js's hook on the Sessions page: its tail response
  // carries the current generation, and only a different one costs a fetch.
  function seen(gen) {
    if (root && String(gen) !== root.getAttribute("data-shell-gen")) {
      check();
    }
  }

  window.ArbiterShell = { check: check, seen: seen };

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
