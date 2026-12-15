(function () {
  var root = document.documentElement;
  var mode = root.getAttribute("data-theme") || "system";

  function systemLight() {
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: light)").matches;
  }

  function applyTheme() {
    var light = mode === "light" || (mode === "system" && systemLight());
    root.classList.toggle("light", light);
  }

  document.addEventListener("change", function (ev) {
    var input = ev.target;
    if (!input || input.name !== "theme" || !input.form || input.form.id !== "theme-form") {
      return;
    }
    mode = input.value;
    applyTheme();
    if (input.form.requestSubmit) {
      input.form.requestSubmit();
    }
  });

  applyTheme();
  if (mode === "system" && window.matchMedia) {
    window.matchMedia("(prefers-color-scheme: light)").addEventListener("change", applyTheme);
  }
})();
