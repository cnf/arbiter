// configview.js — the annotated config page (#103).
//
// Hovering (or focusing) a key shows its path, type and description in the
// side panel. Two toggles, remembered across visits: "show explanations"
// prints every description inline as a YAML comment, "show options not set"
// lists the keys the config could set but does not. Clicking a key copies
// its dotted path.
(function () {
  "use strict";

  var KEY = "arbiter.configview.";

  function init(root) {
    var tree = root.querySelector("#cfgTree");
    var info = root.querySelector("#cfgInfo");
    if (tree && !info) { info = document.getElementById("cfgInfo"); }
    if (!tree || !info || tree.dataset.wired) { return; }
    tree.dataset.wired = "1";

    // The toggles' classes go on the card; find it from the tree, which works
    // whatever element init was called on (the document or an htmx swap
    // target).
    var card = tree.closest(".config-card");
    var pathEl = info.querySelector(".cfg-info-path");
    var typeEl = info.querySelector(".cfg-info-type");
    var docEl = info.querySelector(".cfg-info-doc");

    function show(line) {
      pathEl.textContent = line.dataset.path || "";
      typeEl.textContent = line.dataset.type || "";
      docEl.textContent = line.dataset.doc ||
        (line.classList.contains("cfg-unknown") ? "No description: this is a value or a name you chose." : "");
      var prev = tree.querySelector(".cfg-line.cfg-current");
      if (prev) { prev.classList.remove("cfg-current"); }
      line.classList.add("cfg-current");
    }

    // After a jump the tree scrolls under a still pointer, which fires
    // mouseover on whatever passes under it; ignore that briefly so the
    // panel keeps showing the jump target.
    var holdUntil = 0;
    tree.addEventListener("mouseover", function (e) {
      if (Date.now() < holdUntil) { return; }
      var line = e.target.closest(".cfg-line");
      if (line) { show(line); }
    });
    tree.addEventListener("click", function (e) {
      var key = e.target.closest(".cfg-key");
      if (!key) { return; }
      var line = key.closest(".cfg-line");
      // Inside a <summary> a click would also fold the block; the key copies
      // its path instead, the ▸ marker still folds.
      e.preventDefault();
      show(line);
      if (navigator.clipboard && line.dataset.path) {
        navigator.clipboard.writeText(line.dataset.path).then(function () {
          typeEl.textContent = (line.dataset.type || "") + "  · path copied";
        }, function () {});
      }
    });

    function toggle(id, cls) {
      var box = root.querySelector("#" + id);
      if (!box) { return; }
      var stored = null;
      try { stored = window.localStorage.getItem(KEY + id); } catch (err) { /* private mode */ }
      box.checked = stored === "1";
      var apply = function () {
        card.classList.toggle(cls, box.checked);
        try { window.localStorage.setItem(KEY + id, box.checked ? "1" : "0"); } catch (err) { /* ignore */ }
      };
      box.addEventListener("change", apply);
      apply();
    }
    // Flow steps (#104) jump to their section of the annotated config.
    document.addEventListener("click", function (e) {
      var step = e.target.closest("[data-jump]");
      if (!step) { return; }
      var line = tree.querySelector('.cfg-line[data-path="' + step.dataset.jump + '"]');
      if (!line) { return; }
      if (line.classList.contains("cfg-unset")) {
        // The section is not in the config: show the unset options so the
        // jump lands on its (empty) entry and its description.
        var box = root.querySelector("#cfgUnset") || document.getElementById("cfgUnset");
        if (box && !box.checked) { box.checked = true; box.dispatchEvent(new Event("change")); }
      }
      var block = line.closest("details");
      if (block) { block.open = true; }
      line.scrollIntoView({ block: "center", behavior: "smooth" });
      line.classList.remove("cfg-flash");
      void line.offsetWidth;
      line.classList.add("cfg-flash");
      holdUntil = Date.now() + 1500;
      show(line);
    });

    toggle("cfgExplain", "cfg-explain");
    toggle("cfgUnset", "cfg-show-unset");
  }

  document.addEventListener("DOMContentLoaded", function () { init(document); });
  document.addEventListener("htmx:afterSwap", function (e) { init(e.target); });
})();
