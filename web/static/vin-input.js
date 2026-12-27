/* VIN: single-row input formatted in groups of four.
   OTP: progressive-enhancement per-digit cells that auto-submit on the last digit.
   Both keep the original field in the form as the value holder, so server field
   names and validation are unchanged. */
(function () {
  "use strict";

  var VIN_LENGTH = 19;
  var VIN_GROUP = 4;

  function formatVin(value) {
    var clean = String(value || "").toUpperCase().replace(/[^A-Z0-9]/g, "");
    if (clean.length > VIN_LENGTH) {
      clean = clean.slice(0, VIN_LENGTH);
    }
    return clean.replace(new RegExp("(.{" + VIN_GROUP + "})", "g"), "$1 ").trim();
  }

  function caretAfter(formatted, charCount) {
    var pos = 0;
    var seen = 0;
    while (pos < formatted.length && seen < charCount) {
      if (formatted[pos] !== " ") {
        seen++;
      }
      pos++;
    }
    return pos;
  }

  function bindVinInput(input) {
    if (!input || input.dataset.vinFormatBound === "true") {
      return;
    }
    input.dataset.vinFormatBound = "true";
    input.addEventListener("input", function (e) {
      var cursor = input.selectionStart;
      var previous = input.value;
      var before = cursor === null ? previous : previous.slice(0, cursor);
      var charsBefore = before.replace(/[^A-Z0-9]/gi, "").length;
      var formatted = formatVin(previous);
      var previousClean = previous.replace(/[^A-Z0-9]/g, "").toUpperCase();
      var deleting = e && (e.inputType === "deleteContentBackward" || e.inputType === "deleteContentForward");

      // Backspacing onto a separator space leaves the characters unchanged;
      // remove the preceding character instead so the caret can move left.
      if (deleting && cursor !== null && formatted !== previous && formatted.replace(/ /g, "") === previousClean && charsBefore > 0) {
        var shortened = previousClean.slice(0, charsBefore - 1) + previousClean.slice(charsBefore);
        formatted = formatVin(shortened);
        charsBefore = charsBefore - 1;
      }

      input.value = formatted;
      if (cursor !== null) {
        var pos = caretAfter(formatted, charsBefore);
        input.setSelectionRange(pos, pos);
      }
    });
    input.addEventListener("blur", function () {
      input.value = formatVin(input.value);
    });
  }

  function normalizeDigits(raw) {
    return String(raw || "").replace(/[^0-9]/g, "");
  }

  function makeOtpCells(source) {
    if (!source || source.dataset.cellsBound === "true") {
      return;
    }
    source.dataset.cellsBound = "true";

    var length = Math.max(1, Math.min(10, parseInt(source.getAttribute("maxlength") || "6", 10) || 6));
    var wrapper = document.createElement("div");
    wrapper.className = "code-cells code-cells--otp";
    wrapper.setAttribute("role", "group");
    wrapper.setAttribute("aria-label", "Verification code");
    if (source.id) {
      wrapper.id = source.id + "-cells";
    }

    var cells = [];
    var autofocus = source.hasAttribute("autofocus");
    for (var i = 0; i < length; i++) {
      var cell = document.createElement("input");
      cell.type = "text";
      cell.className = "code-cell";
      cell.setAttribute("inputmode", "numeric");
      cell.setAttribute("autocapitalize", "off");
      cell.setAttribute("autocomplete", i === 0 ? "one-time-code" : "off");
      cell.setAttribute("spellcheck", "false");
      cell.setAttribute("maxlength", "1");
      cell.setAttribute("pattern", "[0-9]");
      cell.setAttribute("aria-label", "Verification code digit " + (i + 1) + " of " + length);
      cell.required = true;
      wrapper.appendChild(cell);
      cells.push(cell);
    }

    var initial = normalizeDigits(source.value).slice(0, length);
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
      var clean = normalizeDigits(text);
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
      if (submitting || !form || firstEmpty() !== -1) {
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
        var ch = normalizeDigits(raw).slice(-1);
        if (!ch) {
          cell.value = "";
          sync();
          return;
        }
        var gap = firstEmpty();
        if (gap !== -1 && gap < index) {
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
        if (!text || !normalizeDigits(text)) {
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
      bindVinInput(vins[i]);
    }
    var otps = document.querySelectorAll("input[data-otp-cells='true']");
    for (var j = 0; j < otps.length; j++) {
      makeOtpCells(otps[j]);
    }
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
