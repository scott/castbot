(function () {
  var sock = null;
  var held = false;
  var canvas = null;
  var keys = {
    Enter: 1, Tab: 1, Escape: 1, Backspace: 1,
    ArrowLeft: 1, ArrowRight: 1, ArrowUp: 1, ArrowDown: 1,
    Home: 1, End: 1, PageUp: 1, PageDown: 1, Delete: 1
  };

  function screen() {
    return document.getElementById("desktop-screen");
  }

  function noteHeld() {
    var note = document.getElementById("desk-note");
    return !!(note && note.getAttribute("data-held") === "1");
  }

  function connect() {
    var root = screen();
    if (!root || root.getAttribute("data-on") === "1") {
      var note = document.getElementById("desk-note");
      if (note) held = note.getAttribute("data-held") === "1";
      return;
    }
    canvas = root.querySelector("canvas");
    var path = root.getAttribute("data-live");
    if (!canvas || !path) return;
    root.setAttribute("data-on", "1");
    held = noteHeld();
    var proto = location.protocol === "https:" ? "wss://" : "ws://";
    var ctx = canvas.getContext("2d");
    sock = new WebSocket(proto + location.host + path);
    sock.binaryType = "blob";
    sock.onmessage = function (ev) {
      if (typeof ev.data === "string") {
        try {
          var msg = JSON.parse(ev.data);
          if (msg && msg.t === "status") held = !!msg.held;
        } catch (err) {}
        return;
      }
      createImageBitmap(ev.data).then(function (bmp) {
        if (!canvas) {
          bmp.close();
          return;
        }
        ctx.drawImage(bmp, 0, 0, canvas.width, canvas.height);
        bmp.close();
      }).catch(function () {});
    };
  }

  function pos(ev) {
    var rect = canvas.getBoundingClientRect();
    var w = rect.width || 1;
    var h = rect.height || 1;
    return {
      x: Math.round((ev.clientX - rect.left) * (canvas.width / w)),
      y: Math.round((ev.clientY - rect.top) * (canvas.height / h))
    };
  }

  function send(obj) {
    if (!held || !sock || sock.readyState !== 1) return;
    sock.send(JSON.stringify(obj));
  }

  document.addEventListener("pointerdown", function (ev) {
    if (!held || !canvas || ev.target !== canvas) return;
    try { canvas.setPointerCapture(ev.pointerId); } catch (err) {}
    var p = pos(ev);
    send({ t: "down", x: p.x, y: p.y });
  });
  document.addEventListener("pointermove", function (ev) {
    if (!held || !canvas || ev.target !== canvas) return;
    var p = pos(ev);
    send({ t: "move", x: p.x, y: p.y });
  });
  document.addEventListener("pointerup", function (ev) {
    if (!held || !canvas) return;
    var p = pos(ev);
    send({ t: "up", x: p.x, y: p.y });
  });
  function typing(ev) {
    var el = ev.target;
    if (!el || !el.tagName) return false;
    var tag = el.tagName;
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || el.isContentEditable;
  }

  document.addEventListener("keydown", function (ev) {
    if (!held || !screen() || typing(ev) || !keys[ev.key]) return;
    ev.preventDefault();
    send({ t: "key", key: ev.key, down: true });
  });
  document.addEventListener("keyup", function (ev) {
    if (!held || !screen() || typing(ev) || !keys[ev.key]) return;
    send({ t: "key", key: ev.key, down: false });
  });

  document.body.addEventListener("htmx:beforeSwap", function (ev) {
    var target = ev.detail && ev.detail.target;
    if (!target || target.id !== "agent-panel") return;
    if (sock) {
      sock.close();
      sock = null;
    }
    canvas = null;
    held = false;
  });
  document.body.addEventListener("htmx:afterSwap", function () {
    connect();
  });
  connect();
})();
