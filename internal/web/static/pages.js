(function () {
  function selected() {
    var out = {};
    var inputs = document.querySelectorAll(".hosted-control input[type=radio]");
    for (var i = 0; i < inputs.length; i++) {
      if (inputs[i].checked) out[inputs[i].name] = inputs[i].value;
    }
    return out;
  }

  function match(raw, state) {
    if (!raw) return true;
    var want;
    try {
      want = JSON.parse(raw);
    } catch (e) {
      return true;
    }
    for (var key in want) {
      if (!Object.prototype.hasOwnProperty.call(want, key)) continue;
      if (state[key] !== want[key]) return false;
    }
    return true;
  }

  function apply() {
    var state = selected();
    var nodes = document.querySelectorAll("[data-when]");
    for (var i = 0; i < nodes.length; i++) {
      if (match(nodes[i].getAttribute("data-when"), state)) nodes[i].removeAttribute("hidden");
      else nodes[i].setAttribute("hidden", "");
    }
  }

  document.addEventListener("change", function (ev) {
    var t = ev.target;
    if (!t || !t.closest || !t.closest(".hosted-control")) return;
    apply();
  });

  function setEditor(open) {
    var editor = document.getElementById("page-editor");
    if (!editor) return;
    var edit = document.querySelector("[data-page-edit]");
    if (open) editor.removeAttribute("hidden");
    else editor.setAttribute("hidden", "");
    if (edit) edit.setAttribute("aria-expanded", open ? "true" : "false");
    if (open) {
      var first = editor.querySelector("input[name=visibility]:checked") || editor.querySelector("[data-page-edit-close]");
      if (first) first.focus();
    } else if (edit) {
      edit.focus();
    }
  }

  function editorOpen() {
    var editor = document.getElementById("page-editor");
    return !!editor && !editor.hasAttribute("hidden");
  }

  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape" && editorOpen()) setEditor(false);
  });

  document.addEventListener("click", function (ev) {
    var t = ev.target;
    if (!t || !t.closest) return;
    if (t.closest("[data-page-edit]")) {
      setEditor(!editorOpen());
      return;
    }
    if (t.closest("[data-page-edit-close]")) {
      setEditor(false);
      return;
    }
    var btn = t.closest("[data-copy]");
    if (!btn) return;
    var text = btn.getAttribute("data-copy") || "";
    if (!text || !navigator.clipboard || !navigator.clipboard.writeText) return;
    navigator.clipboard.writeText(text).then(function () {
      btn.textContent = "Copied";
    }, function () {});
  });
})();
