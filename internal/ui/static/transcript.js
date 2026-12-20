/* transcript.js — interaction for the session transcript page (#53).
 *
 * The page arrives finished: every turn's list row and every turn's inspector
 * markup are already in the document (the inspectors sit in #inspector-src,
 * hidden, until selected). So nothing here fetches data or builds markup —
 * this script only decides what is shown, which is what keeps the page's
 * content identical whether it was rendered by Go or revealed by a click.
 *
 * One rule governs everything below: an element's turn id is its own data-id.
 * Selection, jump-to and the children strip all resolve a turn the same way,
 * so there is no second notion of "current request" to keep in sync.
 */
(function () {
  "use strict";

  var list = document.getElementById("list");
  var pane = document.getElementById("focus-pane");
  var shelf = document.getElementById("inspector-src");
  if (!list || !pane || !shelf) return;

  /* byId caches every loaded turn's inspector by turn id, keyed off whatever
   * ".inspector" markup is currently in the document — not just the shelf's
   * own children. A lazy-loaded window (#73) ships its inspectors in a
   * throwaway ".inspector-src" wrapper next to its rows inside #list, not in
   * the page's original shelf, so a document-wide query is what makes a row
   * loaded by "load more"/"load older" selectable at all; rebuildIndex is
   * re-run after every such swap (see the htmx:afterSwap listener below). */
  var byId = {};
  function rebuildIndex() {
    byId = {};
    var inspectors = document.querySelectorAll(".inspector");
    for (var i = 0; i < inspectors.length; i++) {
      byId[inspectors[i].getAttribute("data-id")] = inspectors[i];
    }
  }
  rebuildIndex();

  var currentId = null;

  /* select shows one turn's inspector. The markup is moved, not copied or
   * rebuilt, so anything the user expanded inside a turn survives leaving and
   * returning to it — the DOM element is the state.
   *
   * The turn being left goes back on the shelf first. Without that, the
   * inspector in the pane is no longer the one the cache points at and the
   * next selection empties the pane and drops the previous turn out of the
   * document for good — it would be gone until a reload. */
  function select(id) {
    var src = byId[String(id)];
    if (!src) return false;
    if (currentId === String(id)) return true;

    var prev = currentId === null ? null : byId[currentId];
    if (prev) {
      prev.hidden = true;
      shelf.appendChild(prev);
    }

    pane.innerHTML = "";
    pane.appendChild(src);
    src.hidden = false;

    var rows = list.querySelectorAll(".row, .child-row");
    for (var j = 0; j < rows.length; j++) {
      rows[j].classList.toggle("selected", rows[j].getAttribute("data-id") === String(id));
    }
    if (overviewRow) overviewRow.classList.toggle("selected", String(id) === OVERVIEW);
    currentId = String(id);
    return true;
  }

  /* The session overview (#94) is selectable like a turn, under the id
   * "overview": its entry sits pinned above the list (outside #list, so a
   * filter or a lazy-load swap never touches it) and it is what the pane
   * shows whenever no turn is. */
  var OVERVIEW = "overview";
  var overviewRow = document.getElementById("overview-row");
  if (overviewRow) {
    overviewRow.addEventListener("click", function () { select(OVERVIEW); });
    overviewRow.addEventListener("keydown", function (ev) {
      if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); select(OVERVIEW); }
    });
  }

  /* unselect puts the inspector back on the shelf, so it is still there to be
   * revealed again without a re-render. */
  function unselect() {
    if (currentId === null) return;
    var el = byId[currentId];
    if (el) {
      el.hidden = true;
      shelf.appendChild(el);
    }
    currentId = null;
  }

  /* selected() is the inspector currently in the pane, if any. */
  function selected() {
    return currentId === null ? null : byId[currentId];
  }

  /* visibleRows are the rows a user can move between with the arrow keys —
   * the list in display order, whether selected or not. Filtering only hides
   * rows, so a hidden row must not be a navigation target. */
  function visibleRows() {
    var all = list.querySelectorAll(".row, .child-row");
    var out = [];
    for (var j = 0; j < all.length; j++) {
      if (all[j].offsetParent !== null) out.push(all[j]);
    }
    return out;
  }

  /* move walks the visible rows by delta from the current one. */
  function move(delta) {
    var rows = visibleRows();
    if (!rows.length) return;
    var at = -1;
    for (var j = 0; j < rows.length; j++) {
      if (rows[j].getAttribute("data-id") === currentId) { at = j; break; }
    }
    if (currentId === OVERVIEW && delta < 0) return;
    var next = at === -1 ? (delta > 0 ? 0 : rows.length - 1) : at + delta;
    if (next < 0 && overviewRow) { select(OVERVIEW); overviewRow.focus({ preventScroll: true }); return; }
    if (next < 0 || next >= rows.length) return;
    select(rows[next].getAttribute("data-id"));
    rows[next].scrollIntoView({ block: "nearest" });
    rows[next].focus({ preventScroll: true });
  }

  /* ---- click to select, on either a turn row or a nested child row ---- */
  list.addEventListener("click", function (ev) {
    var row = ev.target.closest(".row, .child-row");
    if (!row) return;
    select(row.getAttribute("data-id"));
  });

  /* jumplinks inside an inspector: "back to parent" and a parent's children
   * strip both name a turn id, so both go through select. A target that is not
   * loaded yet is reported rather than silently ignored — the reader asked for
   * something specific and deserves to know it was not found. */
  pane.addEventListener("click", function (ev) {
    var link = ev.target.closest("[data-jump]");
    if (!link) return;
    var id = link.getAttribute("data-jump");
    if (select(id)) {
      // A link (a pin origin, #112) selects in place when its turn is loaded
      // instead of reloading the page onto it.
      if (link.hasAttribute("href")) ev.preventDefault();
      var row = list.querySelector('.row[data-id="' + id + '"], .child-row[data-id="' + id + '"]');
      if (row) row.scrollIntoView({ block: "nearest" });
      return;
    }
    // Not loaded: a link opens the page centred on it; anything else says so.
    if (link.hasAttribute("href")) return;
    say("request " + id + " is not on this page — load more turns, or use jump to #");
  });

  /* ---- keyboard: arrows walk the list, and the jump modal is Enter-driven ---
   * Arrow keys are bound on the document rather than the list because focus
   * lives on individual rows (tabindex), and on a row is exactly when the
   * reader wants to keep moving. A key typed into a field is the field's. */
  document.addEventListener("keydown", function (ev) {
    var tag = (ev.target.tagName || "").toLowerCase();
    if (tag === "input" || tag === "textarea" || ev.target.isContentEditable) return;

    if (ev.key === "ArrowDown") {
      ev.preventDefault();
      move(1);
      return;
    }
    if (ev.key === "ArrowUp") {
      ev.preventDefault();
      move(-1);
      return;
    }
    if (ev.key === "/") {
      ev.preventDefault();
      openJump();
      return;
    }
    if (ev.key === "End") {
      ev.preventDefault();
      jumpLatest();
    }
  });

  /* ---- filter: hides entries whose text does not match, in place. The list
   * is already in the DOM, so filtering is a visibility pass and the load-more
   * control stays available — a filter is not a search over unloaded turns. */
  /* The thread picker narrows the same way, over the same loaded turns:
   * "" is every thread, "-" the main thread (entries with no thread key),
   * anything else one child thread. Both filters apply together. */
  var filter = document.getElementById("filter-text");
  var threadFilter = document.getElementById("thread-filter");
  function applyFilters() {
    var q = filter ? filter.value.trim().toLowerCase() : "";
    var th = threadFilter ? threadFilter.value : "";
    var entries = list.querySelectorAll(".entry");
    for (var j = 0; j < entries.length; j++) {
      var hay = (entries[j].getAttribute("data-search") || "").toLowerCase();
      var key = entries[j].getAttribute("data-thread") || "";
      var threadOk = th === "" || (th === "-" ? key === "" : key === th);
      entries[j].hidden = !threadOk || (q !== "" && hay.indexOf(q) === -1);
    }
    /* A selection that the filter just hid is dropped, or the pane would
     * show a turn the list no longer offers. */
    if (currentId !== null) {
      var row = list.querySelector('.row[data-id="' + currentId + '"], .child-row[data-id="' + currentId + '"]');
      if (row && row.offsetParent === null) {
        unselect();
        select(OVERVIEW);
      }
    }
  }
  if (filter) filter.addEventListener("input", applyFilters);
  if (threadFilter) threadFilter.addEventListener("change", applyFilters);
  /* Turns appended later (load more, follow) are filtered too. */
  document.addEventListener("htmx:afterSettle", function () {
    if ((filter && filter.value) || (threadFilter && threadFilter.value)) applyFilters();
  });

  /* ---- the preamble modal: one shared shell, filled by moving the clicked
   * turn's own preamble markup into it (transcriptInspector.html renders one
   * hidden .preamble-src per turn that has one) — never fetched, never
   * rebuilt, so opening it costs no request no matter which turn it's for.
   * The node is moved back to its home inspector on close, the same
   * shelf-and-restore pattern select() uses, so it is still there next time
   * that turn's button is clicked or the turn is revisited. */
  var preambleModal = document.getElementById("preamble-modal");
  var preambleModalBody = document.getElementById("preamble-modal-body");
  var preambleHome = null; // the .preamble-src's own parent, to restore it to

  function openPreamble(src) {
    if (!preambleModal || !preambleModalBody) return;
    preambleHome = src.parentNode;
    preambleModalBody.appendChild(src);
    src.hidden = false;
    preambleModal.classList.add("open");
  }

  function closePreamble() {
    if (!preambleModal) return;
    var src = preambleModalBody ? preambleModalBody.firstElementChild : null;
    if (src && preambleHome) {
      src.hidden = true;
      preambleHome.appendChild(src);
    }
    preambleHome = null;
    preambleModal.classList.remove("open");
  }

  pane.addEventListener("click", function (ev) {
    var trigger = ev.target.closest("[data-preamble-trigger]");
    if (!trigger) return;
    var inspector = trigger.closest(".inspector");
    var src = inspector ? inspector.querySelector(".preamble-src") : null;
    if (src) openPreamble(src);
  });

  if (preambleModal) {
    preambleModal.addEventListener("click", function (ev) {
      if (ev.target === preambleModal || ev.target.hasAttribute("data-preamble-close")) {
        closePreamble();
        return;
      }
      var tab = ev.target.closest(".tab");
      if (!tab) return;
      var want = tab.getAttribute("data-tab");
      var tabs = preambleModal.querySelectorAll(".tab");
      for (var j = 0; j < tabs.length; j++) {
        tabs[j].classList.toggle("active", tabs[j] === tab);
      }
      var panels = preambleModal.querySelectorAll(".preamble-panel");
      for (var k = 0; k < panels.length; k++) {
        panels[k].hidden = panels[k].getAttribute("data-panel") !== want;
      }
    });
  }

  /* ---- headers toggle and "show full": in-place reveals. Both are pure
   * presentation of markup already present, which is why they need no
   * handler beyond a class. */
  pane.addEventListener("click", function (ev) {
    var toggle = ev.target.closest("[data-headers-toggle]");
    if (toggle) {
      var box = toggle.parentNode.querySelector(".headers-box");
      if (box) {
        var open = box.classList.toggle("open");
        toggle.textContent = toggle.textContent.replace(/\s*[▾▸]$/, "") + (open ? " ▾" : " ▸");
      }
      return;
    }
    var expand = ev.target.closest(".expand-link");
    if (expand) {
      var block = expand.previousElementSibling;
      if (block) block.classList.remove("clamped");
      expand.remove();
      return;
    }
  });

  /* ---- the content modal: shows a body's full text. The text is the block's
   * own siblings' content — nothing is fetched, because the server already
   * sent the whole body and only CSS hid the tail of it. */
  var contentModal = document.getElementById("content-modal");
  var contentBody = document.getElementById("content-modal-body");
  if (contentModal && contentBody) {
    contentModal.addEventListener("click", function (ev) {
      if (ev.target === contentModal || ev.target.id === "content-modal-close") {
        contentModal.classList.remove("open");
      }
    });
  }

  /* ---- the JSON dock (#119): a turn's "JSON" button has htmx fetch the
   * rebuilt request into #json-dock, which then takes the list column's
   * place beside the inspector. Each .jn node in it names a stored block
   * (data-hash); hovering one lights the inspector element with the same
   * hash, and hovering an inspector element lights its JSON. A node from an
   * earlier turn (data-origin, not this request) jumps there on click,
   * keeping the dock open on the turn it came from. */
  var jsonDock = document.getElementById("json-dock");
  var tbody = jsonDock ? jsonDock.closest(".body") : null;
  function closeJSON() {
    if (!jsonDock) return;
    jsonDock.hidden = true;
    jsonDock.innerHTML = "";
    if (tbody) tbody.classList.remove("json-open");
    clearLit();
  }
  function jsonOpen() { return jsonDock && !jsonDock.hidden; }

  var lit = [];
  function clearLit() {
    lit.forEach(function (el) { el.classList.remove("linked-hit"); });
    lit = [];
  }
  function light(els) {
    clearLit();
    els.forEach(function (el) { el.classList.add("linked-hit"); });
    lit = els;
  }
  /* inspectorFor finds the inspector elements holding a block: an element's
   * own data-hash, or a tool call's data-hash-alt (its result). */
  function inspectorFor(hash) {
    if (!hash) return [];
    var q = '[data-hash="' + hash + '"], [data-hash-alt="' + hash + '"]';
    return Array.prototype.slice.call(pane.querySelectorAll(q));
  }
  /* inspectorForNode adds the node's data-hash-alt: the same block in the
   * other view, when a guardrail rewrote it (the inspector shows the
   * after-guardrails form, the JSON defaults to the client original). */
  function inspectorForNode(node) {
    var out = inspectorFor(node.getAttribute("data-hash"));
    var alt = node.getAttribute("data-hash-alt");
    return alt ? out.concat(inspectorFor(alt)) : out;
  }
  function jsonFor(hashes) {
    if (!jsonOpen() || !hashes.length) return [];
    var out = [];
    hashes.forEach(function (h) {
      var q = '.jn[data-hash="' + h + '"], .jn[data-hash-alt="' + h + '"]';
      Array.prototype.forEach.call(jsonDock.querySelectorAll(q), function (n) {
        if (out.indexOf(n) < 0) out.push(n);
      });
    });
    return out;
  }

  /* Wrap mode: long lines wrap and strings break at their \n. Remembered
   * across visits, like the list width. */
  var WRAP_KEY = "arbiter.transcript.jsonWrap";
  var jsonWrap = false;
  try { jsonWrap = window.localStorage.getItem(WRAP_KEY) === "1"; } catch (err) { /* private mode */ }
  function applyWrap() {
    if (!jsonDock) return;
    jsonDock.classList.toggle("json-wrap", jsonWrap);
    var box = jsonDock.querySelector("[data-json-wrap]");
    if (box) box.checked = jsonWrap;
  }

  /* scrollToNode brings a JSON node into view vertically only. The browser's
   * own scrollIntoView also scrolls a <pre> sideways to a deep node, which
   * leaves the document cut off on the left. */
  function scrollToNode(node) {
    var body = node.closest(".json-body");
    if (!body) return;
    var nb = node.getBoundingClientRect(), bb = body.getBoundingClientRect();
    if (nb.top < bb.top || nb.bottom > bb.bottom) {
      body.scrollTop += nb.top - bb.top - bb.height / 3;
    }
  }

  if (jsonDock) {
    document.body.addEventListener("htmx:afterSwap", function (ev) {
      if (!ev.detail || !ev.detail.target || ev.detail.target.id !== "json-dock") return;
      jsonDock.hidden = false;
      if (tbody) tbody.classList.add("json-open");
      jsonDock.scrollTop = 0;
      applyWrap();
    });
    jsonDock.addEventListener("click", function (ev) {
      if (ev.target.hasAttribute("data-json-close")) { closeJSON(); return; }
      var node = ev.target.closest(".jn");
      if (!node) return;
      var view = jsonDock.querySelector("[data-json-for]");
      var here = view ? view.getAttribute("data-json-for") : "";
      var origin = node.getAttribute("data-origin");
      if (origin && origin !== here) {
        // History from an earlier turn: select it in place when loaded,
        // else open the page centred on it. The dock keeps this request.
        if (!select(origin)) window.location.href = urlForId(origin);
        return;
      }
      var hit = inspectorForNode(node);
      if (hit.length) {
        hit[0].scrollIntoView({ block: "center", behavior: "smooth" });
        light(hit.concat([node]));
      }
    });
    jsonDock.addEventListener("mouseover", function (ev) {
      var node = ev.target.closest(".jn");
      if (!node) { clearLit(); return; }
      light([node].concat(inspectorForNode(node)));
    });
    jsonDock.addEventListener("change", function (ev) {
      if (!ev.target.hasAttribute("data-json-wrap")) return;
      jsonWrap = ev.target.checked;
      try { window.localStorage.setItem(WRAP_KEY, jsonWrap ? "1" : ""); } catch (err) { /* private mode */ }
      applyWrap();
    });
    jsonDock.addEventListener("mouseleave", clearLit);
    pane.addEventListener("mouseover", function (ev) {
      if (!jsonOpen()) return;
      var el = ev.target.closest("[data-hash]");
      if (!el) { clearLit(); return; }
      var hashes = [el.getAttribute("data-hash")];
      if (el.hasAttribute("data-hash-alt")) hashes.push(el.getAttribute("data-hash-alt"));
      var nodes = jsonFor(hashes);
      if (nodes.length) {
        light([el].concat(nodes));
        scrollToNode(nodes[0]);
      } else {
        clearLit();
      }
    });
  }

  function urlForId(id) {
    var u = new URL(window.location.href);
    u.searchParams.delete("seq");
    u.searchParams.delete("offset");
    u.searchParams.delete("before");
    u.searchParams.set("id", String(id));
    return u.toString();
  }

  /* ---- jump: the modal, and the lookup it performs. Jumping to a turn that
   * is not loaded is a server question — "what is turn N of this session?" —
   * not something to answer by paging the list client-side, so it goes to the
   * jump URL the page was given and lands on the resulting page. */
  var jumpModal = document.getElementById("jump-modal");
  var jumpInput = document.getElementById("jump-input");
  var jumpStatus = document.getElementById("jump-status");
  var jumpTrigger = document.getElementById("jump-trigger");

  function say(msg, bad) {
    if (!jumpStatus) return;
    jumpStatus.textContent = msg;
    jumpStatus.classList.toggle("err", !!bad);
  }

  function openJump() {
    if (!jumpModal) return;
    jumpModal.classList.add("open");
    say("");
    if (jumpInput) {
      jumpInput.value = "";
      jumpInput.focus();
    }
  }

  function closeJump() {
    if (jumpModal) jumpModal.classList.remove("open");
  }

  if (jumpTrigger) jumpTrigger.addEventListener("click", openJump);
  if (jumpModal) {
    jumpModal.addEventListener("click", function (ev) {
      if (ev.target === jumpModal) closeJump();
    });
  }

  if (jumpInput) {
    jumpInput.addEventListener("keydown", function (ev) {
      if (ev.key === "Escape") { closeJump(); return; }
      if (ev.key !== "Enter") return;
      var n = parseInt(jumpInput.value.replace(/[^0-9]/g, ""), 10);
      if (!n || n < 1) { say("give a turn number, e.g. 42", true); return; }
      /* Already on the page: reveal it directly, which is the common case and
       * needs no round trip. */
      var row = list.querySelector('.row[data-seq="' + n + '"]');
      if (row) {
        select(row.getAttribute("data-id"));
        row.scrollIntoView({ block: "center" });
        closeJump();
        return;
      }
      say("turn #" + n + " is on a later page — loading…");
      window.location.href = jumpURL(n);
    });
  }

  /* jumpURL is the page's own URL with the turn number added. The handler
   * answers it by loading the page that contains turn N, so a jump beyond what
   * is loaded is a navigation rather than a client-side page loop. */
  function jumpURL(n) {
    var u = new URL(window.location.href);
    u.searchParams.set("seq", String(n));
    u.searchParams.delete("offset");
    return u.toString();
  }

  /* ---- silence the escape-key handler when nothing is open, so Escape in a
   * normal page does not swallow anything. */
  document.addEventListener("keydown", function (ev) {
    if (ev.key !== "Escape") return;
    if (jsonOpen()) {
      closeJSON();
      return;
    }
    if (preambleModal && preambleModal.classList.contains("open")) {
      closePreamble();
      return;
    }
    if (jumpModal && jumpModal.classList.contains("open")) closeJump();
  });

  /* ---- deep link: if the render named a turn to open with (a jump landed
   * here, or a link carried ?id=), reveal it. This is what makes a jump's
   * destination land on the turn it named rather than at the top. */
  var wanted = window.TRANSCRIPT_SELECTED;
  if (!wanted) wanted = new URL(window.location.href).searchParams.get("id");
  if (wanted && select(wanted)) {
    var row = list.querySelector('.row[data-id="' + wanted + '"], .child-row[data-id="' + wanted + '"]');
    if (row) row.scrollIntoView({ block: "center" });
  } else {
    select(OVERVIEW);
  }

  /* ---- lazy-load pagination (#73): "load more"/"load older" each swap in a
   * window of turns plus that window's own inspector markup. Three things
   * have to happen that a plain htmx append/prepend does not do on its own:
   *
   *   1. byId has to be rebuilt, or a row loaded by this swap has nothing to
   *      select (the bug this whole change exists to fix).
   *   2. A prepend ("load older") changes what is above the scroll position
   *      the reader was already looking at; without compensating, the newly
   *      inserted content pushes their place in the list down and the list
   *      visibly jumps.
   *   3. Scrolling near either edge should load the next window on its own,
   *      not wait for a click — including the case where a window does not
   *      even fill the pane, so there is nothing to scroll in the first
   *      place. */

  /* The list itself never scrolls — .list-pane does (app.css's #list is an
   * unconstrained block; overflow-y: auto lives one level up). Every height/
   * scrollTop below has to act on that ancestor, not on #list, or the load
   * triggers below fire against a box that can never register a visible
   * intersection. */
  var listPane = list.closest(".list-pane") || list.parentElement;

  /* Older-prepend scroll compensation: htmx:beforeSwap/afterSwap bracket the
   * DOM mutation for a given request, so scrollHeight taken in each is a
   * before/after pair for that one swap — not a global before/after that a
   * second, unrelated swap could smuggle a value across. */
  var olderSwapHeight = null;
  list.addEventListener("htmx:beforeSwap", function (ev) {
    var btn = ev.detail && ev.detail.requestConfig && ev.detail.requestConfig.elt;
    if (btn && btn.getAttribute && btn.getAttribute("data-load") === "older") {
      olderSwapHeight = listPane.scrollHeight;
    }
  });

  list.addEventListener("htmx:afterSwap", function (ev) {
    rebuildIndex();
    var btn = ev.detail && ev.detail.requestConfig && ev.detail.requestConfig.elt;
    if (btn && btn.getAttribute && btn.getAttribute("data-load") === "older" && olderSwapHeight !== null) {
      listPane.scrollTop += listPane.scrollHeight - olderSwapHeight;
      olderSwapHeight = null;
    }
    observeLoadButtons();
  });

  /* observeLoadButtons watches whichever "load more"/"load older" buttons
   * are currently in the list and clicks one the moment it becomes visible
   * inside .list-pane — the standard infinite-scroll pattern, and what
   * covers both directions at once: a button revealed by scrolling near
   * either edge, and a button that is already visible right after a swap
   * because the loaded window didn't fill the pane (an explicit fixed
   * window size, #73, trades that possibility for not teaching the server
   * about viewport height). A fresh observer per swap is simplest here — the
   * button elements themselves are replaced on every swap, so there is
   * nothing long-lived to reuse.
   *
   * root: listPane, not the viewport — rootMargin only expands the given
   * root's own box; it does not reach into an intermediate scrollable
   * ancestor's clip the way a viewport root's margin might suggest, so a
   * button sitting just past .list-pane's visible edge reports as not
   * intersecting until root is .list-pane itself (verified empirically:
   * root: null keeps isIntersecting false for a button 30-40px below the
   * pane's bottom edge, well inside the 200px rootMargin, because the
   * observer's clip step uses the pane's unexpanded bounds — rootMargin
   * only applies to the outermost root). */
  var loadObserver = null;
  function observeLoadButtons() {
    if (loadObserver) loadObserver.disconnect();
    var targets = list.querySelectorAll('[data-load="more"], [data-load="older"]');
    if (!targets.length) return;
    loadObserver = new IntersectionObserver(function (entries) {
      entries.forEach(function (entry) {
        if (!entry.isIntersecting) return;
        loadObserver.unobserve(entry.target);
        window.htmx.trigger(entry.target, "click");
      });
    }, { root: listPane, rootMargin: "200px 0px", threshold: 0 });
    for (var i = 0; i < targets.length; i++) loadObserver.observe(targets[i]);
  }
  observeLoadButtons();

  /* ---- latest and follow ----
   *
   * Both work against the end of the loaded list. When later turns exist but
   * are not loaded (the page opened mid-conversation), the end is the
   * "load more" button; once everything is loaded it is the .list-end note. */

  function scrollToEnd() {
    listPane.scrollTop = listPane.scrollHeight;
  }

  function lastRow() {
    var rows = visibleRows();
    for (var j = rows.length - 1; j >= 0; j--) {
      if (rows[j].classList.contains("row")) return rows[j];
    }
    return null;
  }

  /* jumpLatest selects the newest turn. Already loaded: scroll to it. Not
   * loaded: the same server-side jump the "#" modal uses, aimed at the last
   * turn, so one navigation instead of paging forward. */
  function jumpLatest() {
    if (list.querySelector("#more-row")) {
      var total = parseInt(list.getAttribute("data-total"), 10);
      if (total > 0) window.location.href = jumpURL(total);
      return;
    }
    var row = lastRow();
    if (row) select(row.getAttribute("data-id"));
    scrollToEnd();
  }
  var latestBtn = document.getElementById("jump-latest");
  if (latestBtn) latestBtn.addEventListener("click", jumpLatest);

  /* Follow polls for turns past the last one loaded and appends them, using
   * the same "load more" fragment the pagination uses — so a followed turn
   * is rendered by exactly the template a scrolled-to one is. Polling stops
   * while the tab is hidden, as on the Sessions page. */
  var FOLLOW_MS = 5000;
  var followBox = document.getElementById("follow-toggle");
  var followTimer = null;
  var followBusy = false;

  function maxSeq() {
    var rows = list.querySelectorAll(".row[data-seq]");
    var max = 0;
    for (var j = 0; j < rows.length; j++) {
      var n = parseInt(rows[j].getAttribute("data-seq"), 10);
      if (n > max) max = n;
    }
    return max;
  }

  function followTick() {
    if (followBusy || document.hidden) return;
    // Later turns exist but aren't loaded yet: load them the normal way.
    var moreBtn = list.querySelector('#more-row [data-load="more"]');
    if (moreBtn) {
      window.htmx.trigger(moreBtn, "click");
      return;
    }
    var end = list.querySelector(".list-end");
    var after = maxSeq();
    if (!end || after < 1) return;

    var u = new URL(window.location.href);
    u.searchParams.delete("seq");
    u.searchParams.delete("id");
    u.searchParams.delete("before");
    u.searchParams.set("offset", String(after));
    followBusy = true;
    fetch(u.toString(), { headers: { "HX-Request": "true" } })
      .then(function (res) { return res.ok ? res.text() : null; })
      .then(function (html) {
        if (html === null || !end.parentNode) return;
        var tpl = document.createElement("template");
        tpl.innerHTML = html;
        var added = tpl.content.querySelectorAll(".row").length;
        var nodes = Array.prototype.slice.call(tpl.content.childNodes);
        end.replaceWith(tpl.content);
        nodes.forEach(function (n) {
          if (n.nodeType === 1) window.htmx.process(n);
        });
        rebuildIndex();
        observeLoadButtons();
        if (typeof applyFilters === "function") applyFilters();
        // This fetch fires no htmx event, so the htmx:afterSettle redraw
        // never sees followed turns — lay the graph out over them here.
        drawGraph();
        if (added > 0) scrollToEnd();
      })
      .catch(function () { /* retry on the next tick */ })
      .then(function () { followBusy = false; });
  }

  function setFollow(on) {
    if (followTimer) {
      clearInterval(followTimer);
      followTimer = null;
    }
    if (!on) return;
    scrollToEnd();
    followTick();
    followTimer = setInterval(followTick, FOLLOW_MS);
  }

  if (followBox) {
    followBox.checked = false;
    followBox.addEventListener("change", function () { setFollow(followBox.checked); });
  }

  // A followed list that grows by "load more" should also stay pinned.
  list.addEventListener("htmx:afterSwap", function () {
    if (followBox && followBox.checked) scrollToEnd();
  });

  /* ---- the git-graph gutter ----
   * Each thread (data-thread; "" is the main thread) gets a lane spanning its
   * first to last visible entry. Main is laid out first, so it takes lane 0
   * whenever it is present; child threads take the lowest lane free at their
   * first entry, so a lane is reused once its thread has ended. A child
   * thread curves off the main lane at its first entry; a turn's own internal
   * calls (.child-row, classifier today) curve off its node's lane.
   * Computed over the visible entries only, so it is redrawn after every
   * filter change and every swap — the server renders just the status dot. */
  var LANE_W = 16;
  var DOT = 10, KID_DOT = 8; // must match the .graph .dot sizes in app.css
  function laneX(l) { return l * LANE_W + LANE_W / 2; }
  /* gCurve draws a smooth branch-off as an SVG cubic from (x0, top) to
   * (x1, middle). The y axis is 0..100 of the row, stretched to its real
   * height (preserveAspectRatio=none, non-scaling stroke keeps the line
   * 2px); x is real pixels, so the viewBox is the gutter's own width.
   * endFlat bends the curve into the target horizontally (a classifier
   * tick reaching its dot) instead of vertically (a thread joining its
   * lane at the node). */
  var SVG = "http://www.w3.org/2000/svg";
  function gCurve(graph, x0, x1, endFlat) {
    var w = graph.getBoundingClientRect().width || 1;
    var svg = document.createElementNS(SVG, "svg");
    svg.setAttribute("class", "g g-curve");
    svg.setAttribute("viewBox", "0 0 " + w + " 100");
    svg.setAttribute("preserveAspectRatio", "none");
    var d = endFlat
      ? "M" + x0 + ",0 C" + x0 + ",50 " + x0 + ",50 " + x1 + ",50"
      : "M" + x0 + ",0 C" + x0 + ",50 " + x1 + ",0 " + x1 + ",50";
    var path = document.createElementNS(SVG, "path");
    path.setAttribute("d", d);
    path.setAttribute("vector-effect", "non-scaling-stroke");
    svg.appendChild(path);
    graph.appendChild(svg);
  }
  function gEl(graph, cls, css) {
    var s = document.createElement("span");
    s.className = "g " + cls;
    for (var k in css) s.style[k] = css[k];
    graph.appendChild(s);
  }
  function gLine(graph, l, top, bottom) {
    // A line that continues runs 1px past the row, over the entry's border.
    gEl(graph, "g-line", { left: (laneX(l) - 1) + "px", top: top, bottom: bottom === "0" ? "-1px" : bottom });
  }
  function clearGraph(graph) {
    var old = graph.querySelectorAll(".g");
    for (var k = 0; k < old.length; k++) old[k].remove();
  }
  function drawGraph() {
    var all = list.querySelectorAll(".entry");
    var entries = [];
    for (var a = 0; a < all.length; a++) if (!all[a].hidden) entries.push(all[a]);

    var span = {}, keys = [];
    entries.forEach(function (e, i) {
      var key = e.getAttribute("data-thread") || "";
      if (!(key in span)) { span[key] = { start: i, end: i }; keys.push(key); } else span[key].end = i;
    });
    keys.sort(function (x, y) {
      if (x === "") return -1;
      if (y === "") return 1;
      return span[x].start - span[y].start;
    });
    var laneEnd = [];
    keys.forEach(function (key) {
      var s = span[key], l = 0;
      while (l < laneEnd.length && laneEnd[l] >= s.start) l++;
      laneEnd[l] = s.end;
      s.lane = l;
    });
    var lanes = Math.max(laneEnd.length, 1);
    listPane.style.setProperty("--graph-w", (lanes * LANE_W + 8) + "px");

    var main = span[""];
    entries.forEach(function (e, i) {
      var own = span[e.getAttribute("data-thread") || ""];
      var kids = e.querySelectorAll(".child-row .graph");
      var graph = e.querySelector(".row .graph");
      if (!graph) return;
      clearGraph(graph);
      // Lanes passing through this row (any thread other than this row's).
      keys.forEach(function (key) {
        var s = span[key];
        if (s === own || s.start > i || s.end < i) return;
        if (s.start < i || s.end > i) gLine(graph, s.lane, s.start < i ? "0" : "50%", s.end > i ? "0" : "50%");
      });
      // This row's own lane: in from above if the thread began earlier, out
      // below if it continues or the turn has internal calls hanging off it.
      if (own.start < i) gLine(graph, own.lane, "0", "50%");
      if (own.end > i || kids.length) gLine(graph, own.lane, "50%", "0");
      // A child thread's first entry curves off the main lane into its node.
      if (own.start === i && own !== main && main && main.start < i && main.end > i && main.lane < own.lane) {
        gCurve(graph, laneX(main.lane), laneX(own.lane), false);
      }
      var dot = graph.querySelector(".dot");
      if (dot) dot.style.left = (laneX(own.lane) - DOT / 2) + "px";

      for (var c = 0; c < kids.length; c++) {
        var kg = kids[c];
        clearGraph(kg);
        keys.forEach(function (key) {
          var s = span[key];
          if (s !== own && s.start <= i && s.end > i) gLine(kg, s.lane, "0", "0");
        });
        var last = c === kids.length - 1;
        // The lane carries on below only if something on it follows.
        if (own.end > i || !last) gLine(kg, own.lane, "0", "0");
        var kx = laneX(own.lane) + LANE_W * 0.75;
        gCurve(kg, laneX(own.lane), kx - KID_DOT / 2, true);
        var kd = kg.querySelector(".dot");
        if (kd) kd.style.left = (kx - KID_DOT / 2) + "px";
      }
    });
  }
  drawGraph();
  if (filter) filter.addEventListener("input", drawGraph);
  if (threadFilter) threadFilter.addEventListener("change", drawGraph);
  document.addEventListener("htmx:afterSettle", drawGraph);
})();