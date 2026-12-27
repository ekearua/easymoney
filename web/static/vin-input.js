/* Progressive-enhancement character cells for VIN and authenticator OTP fields.
   The original input stays in the form as the hidden value holder, so server
   field names and validation are unchanged. */
(function () {
  "use strict";

  var VIN_LENGTH = 19;
  var VIN_GROUP = 4;

  function normalize(kind, raw) {
    var text = String(raw || "").toUpperCase();
    return kind === "vin"
      ? text.replace(/[^A-Z0-9]/g, "")
      : text.replace(/[^0-9]/g, "");
  }

  function makeCells(source, kind) {
    if (!source || source.dataset.cellsBound === "true") {
      return;
    }
    source.dataset.cellsBound = "true";

    var length = kind === "vin"
      ? VIN_LENGTH
      : Math.max(1, Math.min(10, parseInt(source.getAttribute("maxlength") || "6", 10) || 6));
    var groupSize = kind === "vin" ? VIN_GROUP : 0;
    var wrapper = document.createElement("div");
    wrapper.className = "code-cells " + (kind === "vin" ? "code-cells--vin" : "code-cells--otp");
    wrapper.setAttribute("role", "group");
    wrapper.setAttribute("aria-label", kind === "vin" ? "VIN, grouped in fours" : "Verification code");
    if (source.id) {
      wrapper.id = source.id + "-cells";
    }

    var cells = [];
    var currentGroup = null;
    var autofocus = source.hasAttribute("autofocus");
    for (var i = 0; i < length; i++) {
      if (groupSize === 0 || i % groupSize === 0) {
        currentGroup = document.createElement("div");
        currentGroup.className = "code-group";
        wrapper.appendChild(currentGroup);
      }
      var cell = document.createElement("input");
      cell.type = "text";
      cell.className = "code-cell";
      cell.setAttribute("inputmode", kind === "vin" ? "text" : "numeric");
      cell.setAttribute("autocapitalize", kind === "vin" ? "characters" : "off");
      cell.setAttribute("autocomplete", i === 0 && kind === "otp" ? "one-time-code" : "off");
      cell.setAttribute("spellcheck", "false");
      cell.setAttribute("maxlength", "1");
      cell.setAttribute("pattern", kind === "vin" ? "[A-Za-z0-9]" : "[0-9]");
      cell.setAttribute("aria-label", (kind === "vin" ? "VIN" : "Verification code") +
        " character " + (i + 1) + " of " + length);
      cell.required = true;
      currentGroup.appendChild(cell);
      cells.push(cell);
    }

    var initial = normalize(kind, source.value).slice(0, length);
    for (var j = 0; j < initial.length; j++) {
      cells[j].value = initial[j];
    }

    var form = source.form;
    var submitButton = form ? form.querySelector("button[type=submit], input[type=submit]") : null;
    var submitting = false;

    function sync() {
      source.value = cells.map(function (cell) { return cell.value; }).join("");
    }

    function firstEmpty() {
      for (var k = 0; k < length; k++) {
        if (!cells[k].value) {
          return k;
        }
      }
      return -1;
    }

    function fillFrom(start, text) {
      var clean = normalize(kind, text);
      var cursor = start;
      for (var m = 0; m < clean.length && cursor < length; m++) {
        cells[cursor].value = clean[m];
        cursor++;
      }
      sync();
      var gap = firstEmpty();
      return gap === -1 ? Math.min(cursor, length - 1) : gap;
    }

    function maybeSubmit() {
      if (kind !== "otp" || submitting || !form) {
        return;
      }
      if (firstEmpty() !== -1) {
        return;
      }
      submitting = true;
      if (typeof form.requestSubmit === "function") {
        if (submitButton) {
          form.requestSubmit(submitButton);
        } else {
          form.requestSubmit();
        }
      } else {
        form.submit();
      }
    }

    cells.forEach(function (cell, index) {
      cell.addEventListener("input", function () {
        var raw = cell.value;
        if (raw.length > 1) {
          // Autofill or paste delivered several characters into one cell.
          cell.value = "";
          var target = fillFrom(firstEmpty() === -1 ? 0 : firstEmpty(), raw);
          cells[target].focus();
          maybeSubmit();
          return;
        }
        if (raw === "") {
          cell.value = "";
          sync();
          return;
        }
        var ch = normalize(kind, raw).slice(-1);
        if (!ch) {
          cell.value = "";
          sync();
          return;
        }
        var gap = firstEmpty();
        if (gap !== -1 && gap < index) {
          // Keep characters contiguous so the hidden value matches the cells.
          cell.value = "";
          cells[gap].value = ch;
          sync();
          cells[Math.min(gap + 1, length - 1)].focus();
        } else {
          cell.value = ch;
          sync();
          if (gap !== -1) {
            cells[gap].focus();
          } else if (index < length - 1) {
            cells[index + 1].focus();
          }
        }
        maybeSubmit();
      });

      cell.addEventListener("keydown", function (e) {
        if (e.key === "Backspace" && !cell.value && index > 0) {
          e.preventDefault();
          cells[index - 1].value = "";
          sync();
          cells[index - 1].focus();
        } else if (e.key === "ArrowLeft" && index > 0) {
          e.preventDefault();
          cells[index - 1].focus();
        } else if (e.key === "ArrowRight" && index < length - 1) {
          e.preventDefault();
          cells[index + 1].focus();
        }
      });

      cell.addEventListener("paste", function (e) {
        var clipboard = e.clipboardData || window.clipboardData;
        var text = clipboard ? clipboard.getData("text") : "";
        if (!text || !normalize(kind, text)) {
          return;
        }
        e.preventDefault();
        var gap = firstEmpty();
        var start = text.length > 1 ? (gap === -1 ? 0 : gap) : index;
        var target = fillFrom(start, text);
        cells[target].focus();
        maybeSubmit();
      });

      cell.addEventListener("focus", function () {
        cell.select();
      });
    });

    sync();
    source.parentNode.insertBefore(wrapper, source);
    source.type = "hidden";
    source.removeAttribute("required");
    source.removeAttribute("maxlength");
    source.removeAttribute("pattern");
    source.removeAttribute("autofocus");
    if (autofocus) {
      cells[firstEmpty() === -1 ? 0 : firstEmpty()].focus();
    }
  }

  function init() {
    var vins = document.querySelectorAll("input[data-vin-format='true']");
    for (var i = 0; i < vins.length; i++) {
      makeCells(vins[i], "vin");
    }
    var otps = document.querySelectorAll("input[data-otp-cells='true']");
    for (var j = 0; j < otps.length; j++) {
      makeCells(otps[j], "otp");
    }
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
