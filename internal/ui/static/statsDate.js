// statsDate.js opens the calendar of the Stats page's hidden date field from the
// button that shows the selected day. Picking a date is a change event, which
// htmx turns into the request. Delegated to document, because every choice on
// the page replaces its body.
(function () {
  "use strict";

  document.addEventListener("click", function (ev) {
    var btn = ev.target.closest(".st-pick button");
    if (!btn) {
      return;
    }
    var field = btn.closest(".st-pick").querySelector("input[type=date]");
    try {
      field.showPicker();
    } catch (err) {
      field.focus(); // no showPicker: the field can still be typed in
    }
  });
})();
