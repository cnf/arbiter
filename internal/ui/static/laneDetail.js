// laneDetail.js — drives the Sessions page's persistent detail panel
// (#52's replacement for the old click-opens-a-modal interaction): clicking
// any timeline node renders that node's already-server-rendered data-*
// facts into #detailCol, entirely client-side. No fetch, no second render
// path for the node's own fields — the timeline already carries everything
// the panel needs, just as data attributes instead of visible text (see
// laneRow.html's lane-node/lane-satellite templates).
//
// Delegated to document, same pattern as popover.js/showmore.js, so it
// keeps working after the toolbar's htmx swap replaces #lane-list wholesale.
(function () {
  "use strict";

  var selected = null;
  // hovered is the .lane-row under the pointer (or holding keyboard focus),
  // #114: while nothing is selected the panel shows that session's own view
  // (its hidden .lane-panel-src, server-rendered from lane-session-panel).
  // A selected node always wins; the In view totals show when neither.
  var hovered = null;

  // showResting renders whatever the panel shows when no node is selected:
  // the hovered session, else the In view totals.
  function showResting() {
    var col = document.getElementById("detailCol");
    if (!col) return;
    var src = hovered && hovered.isConnected ? hovered.querySelector(".lane-panel-src") : null;
    if (src) {
      col.innerHTML = src.innerHTML;
      return;
    }
    hovered = null;
    var def = document.getElementById("lane-detail-default-src");
    if (def) {
      col.innerHTML = def.innerHTML;
    }
  }

  function setHovered(row) {
    if (row === hovered) return;
    hovered = row;
    if (!selected) showResting();
  }

  function esc(s) {
    var d = document.createElement("div");
    d.textContent = s == null ? "" : String(s);
    return d.innerHTML;
  }

  function render(node) {
    var d = node.dataset;
    var isStack = node.classList.contains("stack");
    // A client request identified as a title or subagent call says so: kind
    // is who sent it, request kind is what it is, and the latter is the one
    // a reader is looking for.
    var kindLabel = d.kind === "classifier" ? "classifier" : (d.kind || "client");
    if (d.requestKind) kindLabel += " · " + d.requestKind;
    var rows = [
      ["route", d.route || "—"],
      ["provider", d.provider || "—"],
      ["kind", kindLabel],
      ["status", (d.status || "—") + (d.statusWord ? " " + d.statusWord : "")],
      ["cost", d.cost || "—"],
      ["latency", d.latency || "—"],
    ];
    if (isStack) {
      rows.push(["requests", d.count]);
      rows.push(["streamed", d.streamed]);
    }
    if (d.trace) {
      rows.push(["trace", d.trace]);
    }
    var statGrid = rows
      .map(function (r) {
        return (
          '<div class="stat"><dt>' + esc(r[0]) + "</dt><dd>" + esc(r[1]) + "</dd></div>"
        );
      })
      .join("");
    var openLink = "";
    if (d.openHref) {
      openLink = '<a class="open-link" href="' + esc(d.openHref) + '">open in transcript →</a>';
    }
    document.getElementById("detailCol").innerHTML =
      '<div class="node-panel">' +
      "<h2>" +
      (isStack ? esc(d.count) + " requests · 1 turn" : "Request") +
      "</h2>" +
      '<div class="stat-grid">' +
      statGrid +
      "</div>" +
      (d.rationale ? '<div class="hint">' + esc(d.rationale) + "</div>" : "") +
      // #88: Arbiter changed the reasoning sent upstream (a rule's set:, or a
      // wire-format mapping) — marked as a change, never as the client's own.
      (d.reasoning ? '<div class="hint changed">reasoning changed: ' + esc(d.reasoning) + "</div>" : "") +
      (d.flags ? '<div class="hint">⚑ flagged in the reply: ' + esc(d.flags) + "</div>" : "") +
      openLink +
      "</div>";
  }

  function clearSelection() {
    if (selected) {
      selected.classList.remove("is-selected");
      var row = selected.closest(".lane-row");
      if (row) {
        row.classList.remove("selected");
      }
      selected = null;
    }
    showResting();
  }

  // clearSelectionIfWithin is laneLive.js's hook: a lane it just replaced
  // with a freshly rendered copy may have held the current selection, and
  // the DOM node `selected` points at is now detached (removed by the
  // swap). Left alone the panel would keep showing a node that no longer
  // exists on screen, and Escape/click-elsewhere would throw reaching for
  // its .closest(...) on a detached element. Rather than trying to
  // re-select the reappearing node (which may have shifted position or
  // folded into a different node as new turns arrive), the simple and
  // honest behaviour is to fall back to the aggregate view — the same
  // state a click on the lane background produces.
  window.ArbiterLaneDetail = {
    clearSelectionIfWithin: function (row) {
      if (selected && row.contains(selected)) {
        clearSelection();
      }
    },
    // laneReplaced follows a hovered lane across a live swap, so the panel
    // shows the fresh copy's figures instead of falling back to In view.
    laneReplaced: function (oldRow, newRow) {
      if (hovered === oldRow) {
        hovered = newRow;
        if (!selected) showResting();
      }
    },
  };

  function select(node) {
    if (selected === node) {
      clearSelection();
      return;
    }
    if (selected) {
      selected.classList.remove("is-selected");
      var prevRow = selected.closest(".lane-row");
      if (prevRow) {
        prevRow.classList.remove("selected");
      }
    }
    selected = node;
    node.classList.add("is-selected");
    var row = node.closest(".lane-row");
    if (row) {
      row.classList.add("selected");
    }
    render(node);
  }

  document.addEventListener("click", function (ev) {
    var node = ev.target.closest(".node");
    if (node) {
      select(node);
      return;
    }
    // Clicking the lane background (not a node, not the panel itself)
    // restores the default aggregate view.
    if (!ev.target.closest("#detailCol") && !ev.target.closest(".toolbar")) {
      clearSelection();
    }
  });

  // Hover: the session under the pointer. The panel only falls back to In
  // view when the pointer leaves the lane list altogether — not between
  // rows (they touch, and the list's own padding keeps the last one) — so
  // it does not flicker while moving down the list, and not on the way
  // into the panel.
  document.addEventListener("mouseover", function (ev) {
    var scroll = document.getElementById("laneScroll");
    if (!scroll) return;
    if (scroll.contains(ev.target)) {
      var row = ev.target.closest(".lane-row");
      if (row) setHovered(row);
    } else if (!ev.target.closest("#detailCol")) {
      // Moving onto the panel itself keeps the session shown, so its
      // "open transcript" link can be reached.
      setHovered(null);
    }
  });
  document.documentElement.addEventListener("mouseleave", function () {
    setHovered(null);
  });
  // Keyboard: focusing anything inside a lane (a node, the id chip, the
  // title link) counts as hovering it.
  document.addEventListener("focusin", function (ev) {
    var row = ev.target.closest && ev.target.closest("#laneScroll .lane-row");
    if (row) setHovered(row);
  });

  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Enter" || ev.key === " ") {
      var node = ev.target.closest(".node");
      if (node) {
        ev.preventDefault();
        select(node);
      }
    } else if (ev.key === "Escape") {
      clearSelection();
    }
  });
})();
