(function () {
  "use strict";
  function formatVin(value) {
    var clean = String(value || "").toUpperCase().replace(/[^A-Z0-9]/g, "");
    if (clean.length > 19) {
      clean = clean.slice(0, 19);
    }
    return clean.replace(/(.{4})/g, "$1 ").trim();
  }
  function bindVinInput(input) {
    if (!input || input.dataset.vinBound === "true") {
      return;
    }
    input.dataset.vinBound = "true";
    input.addEventListener("input", function () {
      var cursor = input.selectionStart;
      var previous = input.value;
      var formatted = formatVin(previous);
      input.value = formatted;
      if (cursor !== null && formatted.length > previous.length) {
        input.setSelectionRange(Math.min(formatted.length, cursor + 1), Math.min(formatted.length, cursor + 1));
      }
    });
    input.addEventListener("blur", function () {
      input.value = formatVin(input.value);
    });
  }
  function init() {
    var inputs = document.querySelectorAll("input[data-vin-format='true']");
    for (var i = 0; i < inputs.length; i++) {
      bindVinInput(inputs[i]);
    }
  }
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();