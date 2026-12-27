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

  var sbKey = "castbot.sidebar";
  var sbWidthKey = "castbot.sidebarWidth";
  var sbBuckets = [200, 220, 240, 260, 284, 300, 320, 340, 360, 380, 400, 420];
  var sbCollapseSnap = 150;
  var sbDefault = 284;

  function isSidebarCollapsed() {
    try {
      return localStorage.getItem(sbKey) === "collapsed";
    } catch (err) {
      return false;
    }
  }
  function bucketSidebarWidth(px) {
    var best = sbBuckets[0];
    var bestDiff = Math.abs(px - best);
    for (var i = 1; i < sbBuckets.length; i++) {
      var diff = Math.abs(px - sbBuckets[i]);
      if (diff < bestDiff) {
        best = sbBuckets[i];
        bestDiff = diff;
      }
    }
    return best;
  }
  function readSidebarWidth() {
    var stored = 0;
    try {
      stored = parseInt(localStorage.getItem(sbWidthKey), 10);
    } catch (err) {
      stored = 0;
    }
    if (stored >= sbBuckets[0] && stored <= sbBuckets[sbBuckets.length - 1]) {
      return bucketSidebarWidth(stored);
    }
    return sbDefault;
  }
  function currentSidebarWidth() {
    var list = root.classList;
    for (var i = 0; i < list.length; i++) {
      var m = /^sb-w-(\d+)$/.exec(list[i]);
      if (m) {
        return parseInt(m[1], 10);
      }
    }
    return readSidebarWidth();
  }
  function applySidebarWidth(px) {
    var list = root.classList;
    for (var i = list.length - 1; i >= 0; i--) {
      if (/^sb-w-\d+$/.test(list[i])) {
        list.remove(list[i]);
      }
    }
    var val = bucketSidebarWidth(px);
    list.add("sb-w-" + val);
    return val;
  }
  function saveSidebarWidth(px) {
    try {
      localStorage.setItem(sbWidthKey, String(px));
    } catch (err) {}
  }
  function syncSidebarToggle() {
    var collapsed = root.classList.contains("sb-collapsed");
    var btns = document.querySelectorAll("[data-sb-toggle]");
    for (var i = 0; i < btns.length; i++) {
      btns[i].setAttribute("aria-expanded", collapsed ? "false" : "true");
      var label = collapsed ? "Expand sidebar" : "Collapse sidebar";
      btns[i].setAttribute("aria-label", label);
      btns[i].setAttribute("title", label);
    }
    var resizer = document.getElementById("sb-resizer");
    if (resizer) {
      resizer.setAttribute("aria-valuenow", String(collapsed ? 72 : currentSidebarWidth()));
    }
  }
  function setSidebarCollapsed(collapsed) {
    root.classList.toggle("sb-collapsed", !!collapsed);
    try {
      localStorage.setItem(sbKey, collapsed ? "collapsed" : "expanded");
    } catch (err) {}
    if (collapsed) {
      var pop = document.getElementById("search-pop");
      if (pop) {
        pop.hidden = true;
      }
      var s = document.getElementById("search");
      if (s && document.activeElement === s) {
        s.blur();
      }
    }
    syncSidebarToggle();
  }
  function bindSidebarResizer() {
    var resizer = document.getElementById("sb-resizer");
    if (!resizer || resizer.__bound) {
      return;
    }
    resizer.__bound = true;
    var dragging = false;
    var preDragWidth = sbDefault;
    function move(ev) {
      if (!dragging) {
        return;
      }
      var x = Math.round(ev.clientX);
      if (x < sbCollapseSnap) {
        if (!root.classList.contains("sb-collapsed")) {
          root.classList.add("sb-collapsed");
          var pop = document.getElementById("search-pop");
          if (pop) {
            pop.hidden = true;
          }
          var s = document.getElementById("search");
          if (s && document.activeElement === s) {
            s.blur();
          }
          syncSidebarToggle();
        }
        return;
      }
      if (root.classList.contains("sb-collapsed")) {
        root.classList.remove("sb-collapsed");
      }
      applySidebarWidth(x);
      syncSidebarToggle();
    }
    function stop() {
      if (!dragging) {
        return;
      }
      dragging = false;
      document.body.classList.remove("sb-drag");
      document.removeEventListener("mousemove", move);
      document.removeEventListener("mouseup", stop);
      if (root.classList.contains("sb-collapsed")) {
        applySidebarWidth(preDragWidth);
        setSidebarCollapsed(true);
      } else {
        var val = currentSidebarWidth();
        saveSidebarWidth(val);
        setSidebarCollapsed(false);
      }
    }
    resizer.addEventListener("mousedown", function (ev) {
      if (ev.button !== 0) {
        return;
      }
      ev.preventDefault();
      dragging = true;
      preDragWidth = currentSidebarWidth();
      document.body.classList.add("sb-drag");
      document.addEventListener("mousemove", move);
      document.addEventListener("mouseup", stop);
    });
    resizer.addEventListener("dblclick", function (ev) {
      ev.preventDefault();
      setSidebarCollapsed(!root.classList.contains("sb-collapsed"));
    });
    resizer.addEventListener("keydown", function (ev) {
      if (ev.key === "Enter" || ev.key === " ") {
        ev.preventDefault();
        setSidebarCollapsed(!root.classList.contains("sb-collapsed"));
        return;
      }
      if (ev.key !== "ArrowLeft" && ev.key !== "ArrowRight") {
        return;
      }
      ev.preventDefault();
      var collapsed = root.classList.contains("sb-collapsed");
      if (ev.key === "ArrowLeft") {
        if (collapsed) {
          return;
        }
        var idx = sbBuckets.indexOf(currentSidebarWidth());
        if (idx <= 0) {
          setSidebarCollapsed(true);
        } else {
          var next = applySidebarWidth(sbBuckets[idx - 1]);
          saveSidebarWidth(next);
          syncSidebarToggle();
        }
        return;
      }
      if (collapsed) {
        setSidebarCollapsed(false);
        return;
      }
      var cur = sbBuckets.indexOf(currentSidebarWidth());
      if (cur < 0) {
        cur = sbBuckets.indexOf(sbDefault);
      }
      if (cur < sbBuckets.length - 1) {
        var wider = applySidebarWidth(sbBuckets[cur + 1]);
        saveSidebarWidth(wider);
        syncSidebarToggle();
      }
    });
  }
  var initialWidth = readSidebarWidth();
  if (initialWidth !== sbDefault) {
    applySidebarWidth(initialWidth);
  }
  root.classList.toggle("sb-collapsed", isSidebarCollapsed());

  document.addEventListener("click", function (ev) {
    var btn = ev.target && ev.target.closest ? ev.target.closest("[data-sb-toggle]") : null;
    if (!btn) {
      return;
    }
    ev.preventDefault();
    setSidebarCollapsed(!root.classList.contains("sb-collapsed"));
  });

  document.addEventListener("keydown", function (ev) {
    if (ev.key !== "Enter" || ev.shiftKey || ev.isComposing) {
      return;
    }
    var box = ev.target;
    if (!box || box.tagName !== "TEXTAREA") {
      return;
    }
    var composer = box.closest && box.closest("#composer");
    if (!composer || !composer.requestSubmit) {
      return;
    }
    ev.preventDefault();
    if (box.value.trim() !== "") {
      composer.requestSubmit();
    }
  }, true);

  document.addEventListener("DOMContentLoaded", function () {
    var search = document.getElementById("search");
    if (search && search.value && root.classList.contains("sb-collapsed")) {
      setSidebarCollapsed(false);
    }
    syncSidebarToggle();
    bindSidebarResizer();

    document.addEventListener("keydown", function (ev) {
      var tag = document.activeElement && document.activeElement.tagName;
      if (ev.key === "/" && search && tag !== "INPUT" && tag !== "TEXTAREA") {
        ev.preventDefault();
        if (root.classList.contains("sb-collapsed")) {
          setSidebarCollapsed(false);
        }
        search.focus();
      }
    });

    document.body.addEventListener("htmx:afterRequest", function (ev) {
      var elt = ev.detail && ev.detail.elt;
      if (!elt || elt.id !== "composer" || !ev.detail.successful) return;
      elt.reset();
    });

    var shows = document.querySelectorAll("[data-show-password]");
    for (var s = 0; s < shows.length; s++) {
      shows[s].addEventListener("click", function () {
        var input = document.getElementById(this.getAttribute("data-show-password"));
        if (!input) return;
        var show = input.type === "password";
        input.type = show ? "text" : "password";
        this.setAttribute("aria-label", show ? "Hide password" : "Show password");
      });
    }

    var otp = document.getElementById("otp");
    if (otp) {
      var input = otp.querySelector("input");
      var cells = otp.querySelectorAll(".cell");
      var verify = document.getElementById("verify");
      var sent = false;
      function paint() {
        var v = (input.value || "").replace(/\D/g, "").slice(0, 6);
        if (input.value !== v) {
          input.value = v;
        }
        for (var i = 0; i < cells.length; i++) {
          cells[i].textContent = v.charAt(i) || "";
          cells[i].classList.toggle("filled", i < v.length);
          cells[i].classList.toggle("now", i === v.length && v.length < 6);
        }
        if (verify) {
          var ready = v.length === 6;
          verify.disabled = !ready;
          verify.classList.toggle("dis", !ready);
          if (ready) verify.removeAttribute("aria-disabled");
          else verify.setAttribute("aria-disabled", "true");
        }
      }
      input.addEventListener("keydown", function (ev) {
        if (otp.classList.contains("bad") && ev.key && ev.key.length === 1) {
          input.value = "";
          otp.classList.remove("bad");
        }
      });
      input.addEventListener("input", function () {
        if (otp.classList.contains("bad")) {
          otp.classList.remove("bad");
        }
        paint();
        if (!sent && input.value.length === 6 && verify && verify.form) {
          sent = true;
          verify.form.requestSubmit();
        }
      });
      paint();
      input.focus();
    }

    var recovery = document.getElementById("use-recovery");
    if (recovery) {
      recovery.addEventListener("click", function (ev) {
        ev.preventDefault();
        var panel = document.getElementById("recovery-panel");
        var otpWrap = document.getElementById("otp");
        var verify = document.getElementById("verify");
        if (!panel || !otpWrap) return;
        otpWrap.hidden = true;
        panel.hidden = false;
        if (verify) {
          verify.disabled = false;
          verify.classList.remove("dis");
          verify.removeAttribute("aria-disabled");
        }
        var field = panel.querySelector("input");
        if (field) field.focus();
      });
    }

    var clocks = document.querySelectorAll("[data-lock-until]");
    if (clocks.length) {
      var until = Date.parse(clocks[0].getAttribute("data-lock-until"));
      function tick() {
        var ms = until - Date.now();
        if (ms < 0) ms = 0;
        var total = Math.ceil(ms / 1000);
        var m = Math.floor(total / 60);
        var r = total % 60;
        var text = m + ":" + (r < 10 ? "0" : "") + r;
        for (var i = 0; i < clocks.length; i++) {
          if (clocks[i].hasAttribute("data-lock-button")) {
            clocks[i].textContent = "Sign in again in " + text;
          } else {
            clocks[i].textContent = text;
          }
        }
        if (ms === 0) {
          window.location.reload();
        }
      }
      tick();
      window.setInterval(tick, 1000);
    }

    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape") {
        onEscape(e);
      }
    });

    document.addEventListener("change", function (ev) {
      var t = ev.target;
      if (t && t.id === "conn-change" && t.checked) {
        window.requestAnimationFrame(function () {
          var token = document.getElementById("conn-token");
          if (token) {
            token.focus();
          }
        });
        return;
      }
      if (t && t.name === "on" && t.form && t.form.querySelector(".tog")) {
        t.form.submit();
        return;
      }
      if (t && t.name === "trigger_kind" && t.form) {
        var sched = t.form.querySelector("[data-sched-fields]");
        var noSchedule = t.value === "webhook" || t.value === "email";
        if (sched) {
          sched.hidden = noSchedule;
        }
        var saveBtn = document.getElementById("routine-save");
        if (saveBtn) {
          var prevEl = document.getElementById("routine-preview");
          var bad = !noSchedule && prevEl && prevEl.classList.contains("dim");
          saveBtn.disabled = !!bad;
          saveBtn.setAttribute("aria-disabled", bad ? "true" : "false");
        }
        return;
      }
      if (t && t.hasAttribute && t.hasAttribute("data-chat-route-provider") && t.form) {
        syncChatRouteProvider(t.form);
        return;
      }
      if (!t || t.name !== "preset" || !t.form) {
        return;
      }
      var cron = t.form.querySelector("[name=cron]");
      if (cron && t.getAttribute("data-cron")) {
        cron.value = t.getAttribute("data-cron");
        cron.dispatchEvent(new Event("change", { bubbles: true }));
      }
    });
    document.addEventListener("input", function (ev) {
      var t = ev.target;
      if (!t || t.name !== "cron" || !t.form) {
        return;
      }
      var custom = t.form.querySelector("[name=preset][value=custom]");
      if (custom) {
        custom.checked = true;
      }
    });
    document.body.addEventListener("htmx:afterSwap", function (ev) {
      var t = ev.detail && ev.detail.target;
      if (t && t.closest && t.closest(".pending")) return;
      syncAllChatRouteProviders();
      var prev = document.getElementById("routine-preview");
      var save = document.getElementById("routine-save");
      if (!prev || !save) {
        return;
      }
      var trig = document.querySelector('#routine-editor input[name="trigger_kind"]:checked');
      var noSchedule = !!(trig && (trig.value === "webhook" || trig.value === "email"));
      var bad = !noSchedule && prev.classList.contains("dim");
      save.disabled = bad;
      save.setAttribute("aria-disabled", bad ? "true" : "false");
    });

    function syncChatRouteProvider(form) {
      var sel = form && form.querySelector("[data-chat-route-provider]");
      if (!sel) return;
      var isTelegram = sel.value === "telegram";
      var slackEl = form.querySelector("[data-chat-route-slack]");
      var tgEl = form.querySelector("[data-chat-route-telegram]");
      if (slackEl) slackEl.hidden = isTelegram;
      if (tgEl) tgEl.hidden = !isTelegram;
    }
    function syncAllChatRouteProviders() {
      var sels = document.querySelectorAll("[data-chat-route-provider]");
      for (var i = 0; i < sels.length; i++) {
        if (sels[i].form) syncChatRouteProvider(sels[i].form);
      }
    }
    syncAllChatRouteProviders();

    var swatches = document.querySelector(".swatches");
    var preview = document.getElementById("color-preview");
    if (swatches && preview) {
      swatches.addEventListener("change", function () {
        var on = swatches.querySelector('input[name="color"]:checked');
        if (!on) return;
        preview.className = "av lg " + on.value;
      });
    }

    document.addEventListener("click", function (ev) {
      var t = ev.target;
      if (!t || !t.closest) return;
      var codeBtn = t.closest("[data-copy='code']");
      if (codeBtn) {
        var fig = codeBtn.closest("figure");
        var pre = fig && fig.querySelector("pre");
        if (pre) copyText(pre.innerText, codeBtn);
        return;
      }
      var linkBtn = t.closest("[data-copy-link]");
      if (linkBtn) {
        copyText(linkBtn.getAttribute("data-copy-link"), linkBtn);
        return;
      }
      var msgBtn = t.closest("[aria-label='Copy message as markdown']");
      if (msgBtn && msgBtn.getAttribute("data-md")) {
        copyText(decodeMd(msgBtn.getAttribute("data-md")), msgBtn);
        return;
      }
      var emojiToggle = t.closest("[data-emoji-toggle]");
      if (emojiToggle) {
        ev.preventDefault();
        var wrap = emojiToggle.closest(".emoji-wrap");
        var pop = wrap && wrap.querySelector(".emoji-pop");
        if (!pop) return;
        var willOpen = pop.hidden;
        closeEmojiPops();
        if (willOpen) {
          pop.hidden = false;
          pop.style.left = "0px";
          pop.style.top = "";
          pop.style.bottom = "";
          emojiToggle.setAttribute("aria-expanded", "true");
          placeEmojiPop(pop);
        }
        return;
      }
      if (t.closest(".emoji-opt")) {
        window.setTimeout(closeEmojiPops, 0);
        return;
      }
      if (!t.closest(".emoji-wrap")) {
        closeEmojiPops();
      }
    });

    document.addEventListener("keydown", function (ev) {
      if (ev.key !== "Escape") return;
      var open = document.querySelector(".emoji-pop:not([hidden])");
      if (!open) return;
      var wrap = open.closest(".emoji-wrap");
      var btn = wrap && wrap.querySelector("[data-emoji-toggle]");
      closeEmojiPops();
      if (btn) btn.focus();
    });

    document.addEventListener("htmx:afterSwap", function () {
      closeEmojiPops();
    });

    function closeEmojiPops() {
      var pops = document.querySelectorAll(".emoji-pop:not([hidden])");
      for (var i = 0; i < pops.length; i++) {
        pops[i].hidden = true;
        pops[i].style.left = "";
        pops[i].style.top = "";
        pops[i].style.bottom = "";
        var wrap = pops[i].closest(".emoji-wrap");
        var btn = wrap && wrap.querySelector("[data-emoji-toggle]");
        if (btn) btn.setAttribute("aria-expanded", "false");
      }
    }

    function placeEmojiPop(pop) {
      var margin = 8;
      var rect = pop.getBoundingClientRect();
      var vw = window.innerWidth || document.documentElement.clientWidth || 0;
      var vh = window.innerHeight || document.documentElement.clientHeight || 0;
      if (!vw || !rect.width) return;
      var box = pop.closest(".ch-body");
      var limitBottom = box ? Math.min(vh, box.getBoundingClientRect().bottom) : vh;
      if (limitBottom && rect.bottom > limitBottom - margin) {
        pop.style.top = "auto";
        pop.style.bottom = "calc(100% + 6px)";
        rect = pop.getBoundingClientRect();
      }
      var shift = 0;
      if (rect.right > vw - margin) {
        shift = (vw - margin) - rect.right;
      }
      if (rect.left + shift < margin) {
        shift += margin - (rect.left + shift);
      }
      if (shift !== 0) {
        pop.style.left = Math.round(shift) + "px";
      }
    }

    function decodeMd(value) {
      try {
        var bin = atob(value);
        var bytes = new Uint8Array(bin.length);
        for (var i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
        return new TextDecoder().decode(bytes);
      } catch (e) {
        return "";
      }
    }
    function copyText(text, btn) {
      var finish = function () { announceCopy(btn); };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(finish, function () { fallbackCopy(text); finish(); });
      } else {
        fallbackCopy(text);
        finish();
      }
    }
    function fallbackCopy(text) {
      var area = document.createElement("textarea");
      area.value = text;
      document.body.appendChild(area);
      area.select();
      try { document.execCommand("copy"); } catch (e) {}
      document.body.removeChild(area);
    }
    function announceCopy(btn) {
      var live = document.getElementById("copy-status");
      if (live) live.textContent = "Copied";
      if (!btn) return;
      btn.classList.add("done");
      var svg = btn.querySelector("svg");
      var label = btn.querySelector("span");
      var old = svg ? svg.innerHTML : "";
      var oldLabel = label ? label.textContent : "";
      if (svg) {
        svg.innerHTML = '<path d="M4.5 12.5l5 5L19.5 7" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/>';
      }
      if (label && oldLabel === "Copy") label.textContent = "Copied";
      window.setTimeout(function () {
        btn.classList.remove("done");
        if (svg) svg.innerHTML = old;
        if (label && oldLabel) label.textContent = oldLabel;
        if (live) live.textContent = "";
      }, 1500);
    }


  });
})();

var lastPanelTrigger = null;

function storeGet(key) {
  try {
    return localStorage.getItem(key);
  } catch (err) {
    return null;
  }
}

function storeSet(key, value) {
  try {
    localStorage.setItem(key, value);
  } catch (err) {}
}

function sessionGet(key) {
  try {
    return sessionStorage.getItem(key);
  } catch (err) {
    return null;
  }
}

function sessionSet(key, value) {
  try {
    if (value) {
      sessionStorage.setItem(key, value);
    } else {
      sessionStorage.removeItem(key);
    }
  } catch (err) {}
}

function draftKey() {
  var form = document.getElementById("composer");
  if (!form) {
    return "";
  }
  return "draft:" + (form.getAttribute("data-agent-id") || "");
}

function saveDraft() {
  var form = document.getElementById("composer");
  var key = draftKey();
  if (!form || !key) {
    return;
  }
  var box = form.querySelector("textarea");
  if (!box) {
    return;
  }
  sessionSet(key, box.value);
}

function restoreDraft() {
  var form = document.getElementById("composer");
  var key = draftKey();
  if (!form || !key) {
    return;
  }
  var box = form.querySelector("textarea");
  if (!box || box.value) {
    return;
  }
  var saved = sessionGet(key);
  if (saved) {
    box.value = saved;
  }
}

function scrollBox() {
  return document.querySelector(".ch-body");
}

function scrollChatBottom() {
  var box = scrollBox();
  if (!box) {
    return;
  }
  box.scrollTop = box.scrollHeight;
  requestAnimationFrame(function () {
    box.scrollTop = box.scrollHeight;
  });
}

function onGroupChat() {
  return /^\/groups\/[^/]+$/.test(location.pathname);
}

function groupLetter(name) {
  var chars = Array.from(String(name || "").trim());
  if (!chars.length) {
    return "?";
  }
  return chars[0].toUpperCase();
}

function applyGroupTitle(raw, saved) {
  var name = String(raw || "").trim();
  if (!name) {
    name = String(saved || "").trim();
  }
  if (!name) {
    return;
  }
  var letter = groupLetter(name);
  document.querySelectorAll(".s19h .who-btn .nm, .group-pane .pane-h .nm").forEach(function (el) {
    el.textContent = name;
  });
  document.querySelectorAll(".s19h .who-btn .av, .group-pane .pane-h .av").forEach(function (el) {
    el.textContent = letter;
  });
  document.querySelectorAll(".sb a.ag").forEach(function (link) {
    if (link.getAttribute("href") !== location.pathname) {
      return;
    }
    link.setAttribute("title", name);
    var nm = link.querySelector(".nm");
    var av = link.querySelector(".av");
    if (nm) {
      nm.textContent = name;
    }
    if (av) {
      av.textContent = letter;
    }
  });
  var who = document.querySelector(".s19h .who-btn");
  if (who) {
    who.setAttribute("aria-label", "Open " + name);
  }
  var pane = document.querySelector(".group-pane");
  if (pane) {
    pane.setAttribute("aria-label", name + " panel");
  }
  document.querySelectorAll("[data-group-title]").forEach(function (input) {
    input.value = name;
  });
}

function applyGroupRoster(form) {
  var intro = document.querySelector(".group-intro .sub");
  if (!intro || !form) {
    return;
  }
  var names = [];
  form.querySelectorAll('input[name="agent"]:checked').forEach(function (box) {
    var label = box.closest("label");
    var text = label && label.querySelector(".t1");
    if (text && text.textContent) {
      names.push(text.textContent);
    }
  });
  var people = [];
  form.querySelectorAll('input[name="member"]:checked').forEach(function (box) {
    var label = box.closest("label");
    var text = label && label.querySelector(".t1");
    if (text && text.textContent) {
      people.push(text.textContent);
    }
  });
  if (people.length) {
    var me = document.querySelector(".acct .nm");
    if (me && me.textContent) {
      names.push(me.textContent);
    }
    people.forEach(function (name) {
      names.push(name);
    });
  }
  var who = "";
  if (names.length === 1) {
    who = "With " + names[0] + ".";
  } else if (names.length === 2) {
    who = "With " + names[0] + " and " + names[1] + ".";
  } else if (names.length > 2) {
    who = "With " + names.slice(0, -1).join(", ") + ", and " + names[names.length - 1] + ".";
  }
  var rest = "Agents here can reply. Mention one with @Name when you want that agent to reply.";
  intro.textContent = who ? who + " " + rest : rest;
}

function applyGroupPlace() {
  var pin = document.querySelector('.group-pane form[action$="/pin"] button');
  var sel = document.querySelector('.group-pane select[name="section"]');
  var pinned = !!(pin && pin.textContent.trim() === "Unpin");
  var section = "";
  if (sel && sel.value && sel.value !== "groups" && sel.selectedIndex >= 0) {
    section = sel.options[sel.selectedIndex].text;
  }
  var text = pinned ? "Pinned" : "Group chat";
  if (section) {
    text += " · " + section;
  }
  document.querySelectorAll(".s19h .who-btn .sub, .group-pane .pane-h .sub").forEach(function (el) {
    el.textContent = text;
  });
}

function copyGroupTitle(form) {
  var title = document.querySelector('.group-pane form[action$="/edit"] input[name="title"]');
  if (!title || !form) {
    return;
  }
  form.querySelectorAll("[data-group-title]").forEach(function (input) {
    input.value = title.value;
  });
}

function groupPaneQuery(scope, selector) {
  if (!scope || !scope.querySelector) {
    scope = document;
  }
  if (scope.classList && scope.classList.contains("group-pane")) {
    return scope.querySelector(selector);
  }
  return scope.querySelector(".group-pane " + selector);
}

function bindGroupSetup(root) {
  var scope = root && root.querySelector ? root : document;
  var edit = groupPaneQuery(scope, 'form[action$="/edit"]');
  if (edit && !edit.dataset.bound) {
    edit.dataset.bound = "1";
    var title = edit.querySelector('input[name="title"]');
    var cancel = edit.querySelector("a.btn");
    if (cancel) {
      cancel.addEventListener("mousedown", function () {
        edit.dataset.skip = "1";
      });
    }
    if (title) {
      title.addEventListener("input", function () {
        applyGroupTitle(title.value, title.getAttribute("data-saved") || "");
      });
      title.addEventListener("change", function () {
        window.setTimeout(function () {
          if (edit.dataset.skip) {
            delete edit.dataset.skip;
            return;
          }
          if (title.value.trim() === (title.getAttribute("data-saved") || "").trim()) {
            return;
          }
          edit.requestSubmit();
        }, 0);
      });
    }
    edit.querySelectorAll('input[name="agent"], input[name="member"]').forEach(function (box) {
      box.addEventListener("mousedown", function () {
        edit.dataset.skip = "1";
      });
      box.addEventListener("change", function () {
        applyGroupRoster(edit);
        edit.requestSubmit();
      });
    });
  }
  var forms = [];
  var pinForm = groupPaneQuery(scope, 'form[action$="/pin"]');
  var sectionForm = groupPaneQuery(scope, 'form[action$="/section"]');
  if (pinForm) {
    forms.push(pinForm);
  }
  if (sectionForm) {
    forms.push(sectionForm);
  }
  forms.forEach(function (form) {
    if (form.dataset.bound) {
      return;
    }
    form.dataset.bound = "1";
    form.addEventListener("submit", function () {
      copyGroupTitle(form);
    });
  });
  var section = groupPaneQuery(scope, 'select[name="section"]');
  if (section && !section.dataset.bound) {
    section.dataset.bound = "1";
    section.addEventListener("mousedown", function () {
      if (edit) {
        edit.dataset.skip = "1";
      }
    });
    section.addEventListener("change", function () {
      applyGroupPlace();
      if (section.form) {
        section.form.requestSubmit();
      }
    });
  }
  var pin = pinForm && pinForm.querySelector("button");
  if (pin && !pin.dataset.bound) {
    pin.dataset.bound = "1";
    pin.addEventListener("mousedown", function () {
      if (edit) {
        edit.dataset.skip = "1";
      }
    });
  }
}

function agentPanelTab() {
  var tab = storeGet("castbot.panelTab") || "agent";
  if (!tab || tab === "closed" || tab === "group" || tab === "share") {
    return "agent";
  }
  return tab;
}

function sharedChat() {
  return !!(document.body && document.body.getAttribute("data-shared") === "1");
}

function keepPanelTab(name) {
  return !!name && name !== "group" && name !== "share";
}

function panelOpen() {
  var panel = document.getElementById("agent-panel");
  return !!(panel && !panel.hidden && panel.classList.contains("s19pane"));
}

function chatURL() {
  var path = location.pathname;
  var groupForm = path.match(/^\/groups\/([^/]+)\/(?:edit|delete)$/);
  if (groupForm) {
    path = "/groups/" + groupForm[1];
  }
  var q = new URLSearchParams(location.search);
  q.delete("panel");
  q.delete("routine");
  q.delete("file");
  q.delete("edit");
  q.delete("view");
  q.delete("give");
  q.delete("revoke");
  q.delete("confirm");
  var next = path;
  if (q.toString()) {
    next += "?" + q.toString();
  }
  return next;
}

function armPanelHistory() {
  var panel = new URLSearchParams(location.search).get("panel");
  if (!panel || panel === "closed") {
    return;
  }
  if (history.state && history.state.castbotPanel) {
    return;
  }
  var here = location.pathname + location.search + location.hash;
  history.replaceState(null, "", chatURL());
  history.pushState({ castbotPanel: true }, "", here);
}

function bootPanel() {
  var q = new URLSearchParams(location.search);
  if (q.get("panel") === "closed") {
    storeSet("castbot.panel", "closed");
    q.delete("panel");
    var closed = location.pathname + (q.toString() ? "?" + q.toString() : "") + location.hash;
    location.replace(closed);
    return;
  }
  var onAgent = /^\/agents\/[^/]+$/.test(location.pathname);
  var onGroup = onGroupChat();
  var panel = q.get("panel");
  if ((onAgent || onGroup) && !panel) {
    var wide = window.matchMedia && window.matchMedia("(min-width: 1280px)").matches;
    var pref = storeGet("castbot.panel");
    if (wide && pref !== "closed") {
      window.__castbotOpen = onGroup ? "group" : (sharedChat() ? "share" : agentPanelTab());
    }
  }
  if (panel) {
    storeSet("castbot.panel", "open");
    if (keepPanelTab(panel) && !sharedChat()) {
      storeSet("castbot.panelTab", panel);
    }
    armPanelHistory();
  }
  window.__castbotShown = location.pathname;
}

function hidePanel() {
  var panel = document.getElementById("agent-panel");
  if (panel && !panel.hidden) {
    var ph = document.createElement("aside");
    ph.id = "agent-panel";
    ph.hidden = true;
    panel.replaceWith(ph);
  }
  var app = document.querySelector(".app");
  if (app) {
    app.classList.remove("with-pane");
    app.classList.remove("wide-pane");
  }
  var resizer = document.getElementById("pane-resizer");
  if (resizer) {
    resizer.hidden = true;
  }
  document.body.classList.remove("p-slide");
  var main = document.querySelector(".main");
  var sb = document.querySelector(".sb");
  if (main) {
    main.removeAttribute("inert");
  }
  if (sb) {
    sb.removeAttribute("inert");
  }
  var tog = document.querySelector("[data-panel-toggle]");
  if (tog) {
    tog.setAttribute("aria-expanded", "false");
    tog.classList.remove("on");
  }
}

function restoreFocus() {
  var el = lastPanelTrigger;
  if (el && el.isConnected) {
    var box = el.getBoundingClientRect();
    if (box.width > 0 && box.height > 0) {
      el.focus();
      return;
    }
  }
  var area = document.querySelector("#composer textarea");
  if (area) {
    area.focus();
  }
}

function closeAgentPanel() {
  window.__castbotPanelPending = false;
  if (window.castbotDesk && window.castbotDesk.close) {
    window.castbotDesk.close();
  }
  storeSet("castbot.panel", "closed");
  history.replaceState(null, "", chatURL());
  hidePanel();
  restoreFocus();
  rememberView();
}

function openDefaultPanel() {
  var tab = window.__castbotOpen;
  if (!tab || !window.htmx || panelOpen()) {
    return;
  }
  var q = new URLSearchParams(location.search);
  if (q.get("panel")) {
    return;
  }
  q.set("panel", tab);
  var url = location.pathname + "?" + q.toString() + location.hash;
  // Shot pages click Send as soon as the document is ready. Hold that until
  // this swap has laid out, or the click lands on the pane instead of Send.
  window.__castbotPanelPending = true;
  var req;
  try {
    req = window.htmx.ajax("GET", url, { target: "#agent-panel", swap: "outerHTML" });
  } catch (err) {
    window.__castbotPanelPending = false;
  }
  if (req && typeof req.finally === "function") {
    req.finally(function () {
      window.requestAnimationFrame(function () {
        window.requestAnimationFrame(function () {
          window.__castbotPanelPending = false;
        });
      });
    });
  } else if (window.__castbotPanelPending) {
    window.__castbotPanelPending = false;
  }
  history.pushState({ castbotPanel: true }, "", url);
  storeSet("castbot.panel", "open");
  if (keepPanelTab(tab)) {
    storeSet("castbot.panelTab", tab);
  }
}

function agentSwitchURL(link) {
  var raw = link.getAttribute("href") || "";
  if (!raw || raw.charAt(0) === "#") {
    return "";
  }
  var url;
  try {
    url = new URL(raw, location.origin);
  } catch (err) {
    return "";
  }
  if (url.origin !== location.origin) {
    return "";
  }
  var agent = /^\/agents\/[^/]+$/.test(url.pathname);
  var group = /^\/groups\/[^/]+$/.test(url.pathname);
  if (!agent && !group) {
    return "";
  }
  if (!url.searchParams.get("panel")) {
    if (group) {
      url.searchParams.set("panel", "group");
    } else if (link.getAttribute("data-shared") === "1") {
      url.searchParams.set("panel", "share");
    } else {
      var current = new URLSearchParams(location.search).get("panel");
      if (!current || current === "group" || current === "share" || current === "closed") {
        current = agentPanelTab();
      }
      url.searchParams.set("panel", current);
    }
  }
  return url.pathname + url.search;
}

function switchChat(url, fromPop) {
  var clean = String(url || "").split("#")[0];
  if (!clean) {
    return;
  }
  window.__castbotSwitch = { url: clean, push: !fromPop };
  saveDraft();
  if (!window.htmx || !document.getElementById("stage")) {
    location.assign(url);
    return;
  }
  window.htmx.ajax("GET", clean, { target: "#stage", swap: "innerHTML" });
}

function applyStageMeta() {
  var meta = document.getElementById("stage-meta");
  if (!meta) {
    return;
  }
  var title = meta.getAttribute("data-title");
  if (title) {
    document.title = title;
  }
  var body = meta.getAttribute("data-body");
  if (body) {
    document.body.className = body;
  }
  var agent = meta.getAttribute("data-agent");
  if (agent) {
    document.body.setAttribute("data-agent", agent);
  } else {
    document.body.removeAttribute("data-agent");
  }
  if (meta.getAttribute("data-shared") === "1") {
    document.body.setAttribute("data-shared", "1");
  } else {
    document.body.removeAttribute("data-shared");
  }
}

function markSidebar(path) {
  var links = document.querySelectorAll(".sb a.ag");
  for (var i = 0; i < links.length; i++) {
    var href = (links[i].getAttribute("href") || "").split("?")[0];
    var on = href === path;
    links[i].classList.toggle("on", on);
    if (on) {
      links[i].setAttribute("aria-current", "page");
    } else {
      links[i].removeAttribute("aria-current");
    }
  }
}

function settleSwitchedChat() {
  applyStageMeta();
  var panel = document.getElementById("agent-panel");
  syncPanelChrome(panel);
  armPanelLinks(panel);
  bindGroupSetup(panel);
  filterApprovals();
  restoreDraft();
  scrollChatBottom();
  var form = document.getElementById("composer");
  if (form && form.getAttribute("data-agent-id")) {
    sessionSet("castbot.lastAgent", form.getAttribute("data-agent-id"));
  }
  rememberView();
}

function rememberView() {
  if (location.pathname === "/settings" || location.pathname.indexOf("/settings/") === 0) {
    return;
  }
  sessionSet("castbot.back", location.href);
}

function closeSettings() {
  var back = sessionGet("castbot.back");
  if (back) {
    try {
      var url = new URL(back);
      if (url.origin === location.origin && url.pathname.indexOf("/settings") !== 0) {
        location.assign(url.pathname + url.search + url.hash);
        return;
      }
    } catch (err) {}
  }
  var last = sessionGet("castbot.lastAgent");
  if (last) {
    location.assign("/agents/" + encodeURIComponent(last));
    return;
  }
  location.assign("/");
}

function onEscape(ev) {
  var fp = document.getElementById("file-preview");
  if (fp && !fp.hidden && window.castbotFiles && window.castbotFiles.closePreview) {
    window.castbotFiles.closePreview();
    ev.preventDefault();
    return;
  }
  if (window.castbotDesk && window.castbotDesk.isOpen && window.castbotDesk.isOpen()) {
    window.castbotDesk.shrink();
    ev.preventDefault();
    return;
  }
  var dialog = document.querySelector(".rmodal:not([hidden]), .modal:not([hidden]), .smodal:not([hidden])");
  if (dialog) {
    var close = dialog.querySelector("[data-close]");
    if (close) {
      close.click();
    }
    ev.preventDefault();
    return;
  }
  var closes = document.querySelectorAll("a.sclose[href]");
  for (var i = 0; i < closes.length; i++) {
    if (closes[i].offsetParent !== null) {
      ev.preventDefault();
      location.assign(closes[i].getAttribute("href"));
      return;
    }
  }
  if (document.body.classList.contains("p-set") || document.querySelector("[data-sclose]")) {
    if (location.pathname === "/settings" || location.pathname.indexOf("/settings/") === 0) {
      ev.preventDefault();
      closeSettings();
      return;
    }
  }
  if (panelOpen()) {
    ev.preventDefault();
    closeAgentPanel();
  }
}

var paneKey = "castbot.paneWidth";
var paneMin = 300;
var paneMax = 760;
var paneStep = 20;

function defaultPaneWidth() {
  var app = document.querySelector(".app");
  if (app && app.classList.contains("wide-pane")) {
    return 540;
  }
  if (window.matchMedia && window.matchMedia("(min-width: 1600px)").matches) {
    return 480;
  }
  return 400;
}

function readStoredPaneWidth() {
  var stored = 0;
  try {
    stored = parseInt(localStorage.getItem(paneKey), 10);
  } catch (e) {
    stored = 0;
  }
  if (stored >= paneMin && stored <= paneMax) {
    return bucketPaneWidth(stored);
  }
  return 0;
}

function readPaneWidth() {
  return readStoredPaneWidth() || defaultPaneWidth();
}

function bucketPaneWidth(px) {
  var bucket = Math.round(px / paneStep) * paneStep;
  if (bucket < paneMin) {
    bucket = paneMin;
  }
  if (bucket > paneMax) {
    bucket = paneMax;
  }
  return bucket;
}

function syncPaneResizerAria() {
  var resizer = document.getElementById("pane-resizer");
  if (resizer) {
    resizer.setAttribute("aria-valuenow", String(readComputedPaneWidth()));
  }
}

function clearPaneWidthClass() {
  var app = document.querySelector(".app");
  if (!app) {
    return;
  }
  var list = app.classList;
  for (var i = list.length - 1; i >= 0; i--) {
    if (/^pane-w-\d+$/.test(list[i])) {
      list.remove(list[i]);
    }
  }
  syncPaneResizerAria();
}

function applyPaneWidth(px) {
  var app = document.querySelector(".app");
  if (!app) {
    return;
  }
  clearPaneWidthClass();
  app.classList.add("pane-w-" + bucketPaneWidth(px));
  syncPaneResizerAria();
}

function bindPaneResizer() {
  var resizer = document.getElementById("pane-resizer");
  var app = document.querySelector(".app");
  if (!resizer || !app) {
    return;
  }
  var phone = window.matchMedia && window.matchMedia("(max-width: 760px)").matches;
  var open = app.classList.contains("with-pane");
  resizer.hidden = !open || phone;
  syncPaneResizerAria();
  if (resizer.__bound) {
    return;
  }
  resizer.__bound = true;
  var dragging = false;
  var moved = false;
  function stop() {
    if (!dragging) {
      return;
    }
    dragging = false;
    document.body.classList.remove("pane-drag");
    document.removeEventListener("mousemove", move);
    document.removeEventListener("mouseup", stop);
    if (moved) {
      var val = readComputedPaneWidth();
      applyPaneWidth(val);
      try {
        localStorage.setItem(paneKey, String(val));
      } catch (e) {}
    }
  }
  function move(ev) {
    if (!dragging) {
      return;
    }
    moved = true;
    var w = Math.round(window.innerWidth - ev.clientX);
    if (w < paneMin) {
      w = paneMin;
    }
    if (w > paneMax) {
      w = paneMax;
    }
    applyPaneWidth(w);
  }
  resizer.addEventListener("mousedown", function (ev) {
    if (ev.button !== 0) {
      return;
    }
    ev.preventDefault();
    dragging = true;
    moved = false;
    document.body.classList.add("pane-drag");
    document.addEventListener("mousemove", move);
    document.addEventListener("mouseup", stop);
  });
  resizer.addEventListener("dblclick", function (ev) {
    ev.preventDefault();
    clearPaneWidthClass();
    try {
      localStorage.removeItem(paneKey);
    } catch (e) {}
  });
  resizer.addEventListener("keydown", function (ev) {
    if (ev.key !== "ArrowLeft" && ev.key !== "ArrowRight") {
      return;
    }
    ev.preventDefault();
    var step = ev.shiftKey ? 40 : paneStep;
    var next = bucketPaneWidth(readComputedPaneWidth() + (ev.key === "ArrowLeft" ? step : -step));
    applyPaneWidth(next);
    try {
      localStorage.setItem(paneKey, String(next));
    } catch (e) {}
  });
}

if (window.matchMedia && !window.__castbotPaneMQ) {
  window.__castbotPaneMQ = true;
  var panePhoneMQ = window.matchMedia("(max-width: 760px)");
  if (panePhoneMQ && panePhoneMQ.addEventListener) {
    panePhoneMQ.addEventListener("change", bindPaneResizer);
  }
}

function readComputedPaneWidth() {
  var app = document.querySelector(".app");
  if (app) {
    var list = app.classList;
    for (var i = 0; i < list.length; i++) {
      var m = /^pane-w-(\d+)$/.exec(list[i]);
      if (m) {
        return parseInt(m[1], 10);
      }
    }
  }
  return defaultPaneWidth();
}

function syncPanelChrome(panel) {
  var app = document.querySelector(".app");
  var open = panel && !panel.hidden && panel.classList.contains("s19pane");
  if (app) {
    app.classList.toggle("with-pane", !!open);
    app.classList.toggle("wide-pane", !!(open && panel.classList.contains("wide")));
  }
  var stored = readStoredPaneWidth();
  if (stored) {
    applyPaneWidth(stored);
  } else {
    clearPaneWidthClass();
  }
  bindPaneResizer();
  if (open) {
    document.body.classList.add("p-slide");
  }
  var tog = document.querySelector("[data-panel-toggle]");
  if (tog) {
    tog.setAttribute("aria-expanded", open ? "true" : "false");
    tog.classList.toggle("on", !!open);
  }
  var phone = window.matchMedia && window.matchMedia("(max-width: 760px)").matches;
  var main = document.querySelector(".main");
  var sb = document.querySelector(".sb");
  var dialog = document.querySelector(".rmodal");
  if (phone && open && !dialog) {
    panel.setAttribute("aria-modal", "true");
    if (main) {
      main.setAttribute("inert", "");
    }
    if (sb) {
      sb.setAttribute("inert", "");
    }
  } else if (panel) {
    panel.removeAttribute("aria-modal");
    if (main) {
      main.removeAttribute("inert");
    }
    if (sb) {
      sb.removeAttribute("inert");
    }
  }
}

function focusPanelTab(panel) {
  if (!panel) {
    return;
  }
  var hash = (location.hash || "").replace("#", "");
  if (hash === "replace-open" || hash === "replace-hint") {
    var opener = document.getElementById(hash);
    if (opener) {
      opener.focus();
      return;
    }
  }
  var tab = panel.querySelector(".ptabs a.on") || panel.querySelector(".ptabs a");
  if (tab) {
    tab.focus();
    return;
  }
  var items = panel.querySelectorAll("a, button, input, select, textarea");
  for (var i = 0; i < items.length; i++) {
    if (items[i].offsetParent !== null) {
      items[i].focus();
      return;
    }
  }
}

function armPanelLinks(root) {
  var panel = (root && root.id === "agent-panel") ? root : document.getElementById("agent-panel");
  if (!panel || !window.htmx) {
    return;
  }
  var links = panel.querySelectorAll("a[href]");
  for (var i = 0; i < links.length; i++) {
    var a = links[i];
    if (a.hasAttribute("data-close-panel") || a.hasAttribute("hx-get")) {
      continue;
    }
    var href = a.getAttribute("href") || "";
    if (href.charAt(0) === "#" || href.indexOf("panel=") < 0) {
      continue;
    }
    if (href.indexOf("/agents/") !== 0 && href.indexOf("/groups/") !== 0) {
      continue;
    }
    a.setAttribute("hx-get", href);
    a.setAttribute("hx-target", "#agent-panel");
    a.setAttribute("hx-swap", "outerHTML");
    a.setAttribute("hx-push-url", "false");
    if (!a.hasAttribute("data-panel-tab")) {
      a.setAttribute("data-panel-nested", "");
    }
    window.htmx.process(a);
  }
}

function pruneFlashToasts(box) {
  var host = box || document.getElementById("toasts");
  if (!host) {
    return;
  }
  var flashes = Array.prototype.slice.call(host.querySelectorAll(".toast.flash"));
  var seen = Object.create(null);
  var kept = [];
  for (var i = flashes.length - 1; i >= 0; i--) {
    var node = flashes[i];
    var grow = node.querySelector(".grow");
    var text = ((grow ? grow.textContent : node.textContent) || "").trim();
    var key = (node.classList.contains("err") ? "err:" : "ok:") + text;
    if (seen[key] || kept.length >= 3) {
      node.remove();
      continue;
    }
    seen[key] = true;
    kept.push(node);
  }
}

function armToasts(root) {
  pruneFlashToasts(root && root.id === "toasts" ? root : null);
  var nodes = (root || document).querySelectorAll(".s19toast, .toast.flash");
  for (var i = 0; i < nodes.length; i++) {
    (function (node) {
      if (node.getAttribute("data-armed")) {
        return;
      }
      node.setAttribute("data-armed", "1");
      window.setTimeout(function () {
        if (node.parentNode) {
          node.remove();
        }
      }, 8000);
    })(nodes[i]);
  }
}

var settingsObserver = null;

function watchSettings() {
  if (settingsObserver) {
    settingsObserver.disconnect();
    settingsObserver = null;
  }
  if (location.pathname !== "/settings" || !("IntersectionObserver" in window)) {
    return;
  }
  var chips = document.querySelectorAll(".stoc a");
  if (!chips.length) {
    return;
  }
  var sections = document.querySelectorAll(".set-wrap > section");
  var obs = new IntersectionObserver(function (entries) {
    var best = null;
    for (var i = 0; i < entries.length; i++) {
      if (entries[i].isIntersecting && (!best || entries[i].intersectionRatio >= best.intersectionRatio)) {
        best = entries[i];
      }
    }
    if (!best) {
      return;
    }
    var id = best.target.id || "";
    var heading = best.target.querySelector("h3");
    if (heading && heading.id && id !== "usage") {
      id = heading.id;
    }
    for (var j = 0; j < chips.length; j++) {
      var href = chips[j].getAttribute("href") || "";
      var on = href === "/settings#" + id || href.indexOf("#" + id) === href.length - ("#" + id).length;
      chips[j].classList.toggle("on", on);
      if (on) {
        chips[j].setAttribute("aria-current", "true");
      } else {
        chips[j].removeAttribute("aria-current");
      }
    }
  }, { threshold: [0.3, 0.6] });
  settingsObserver = obs;
  for (var n = 0; n < sections.length; n++) {
    obs.observe(sections[n]);
  }
}

function trapPanelTab(ev) {
  if (ev.key !== "Tab" || !panelOpen()) {
    return;
  }
  if (!(window.matchMedia && window.matchMedia("(max-width: 760px)").matches)) {
    return;
  }
  if (document.querySelector(".rmodal")) {
    return;
  }
  var panel = document.getElementById("agent-panel");
  var items = panel.querySelectorAll("a, button, input, textarea, select");
  var list = [];
  for (var i = 0; i < items.length; i++) {
    if (items[i].disabled) {
      continue;
    }
    var box = items[i].getBoundingClientRect();
    if (box.width < 1 && box.height < 1) {
      continue;
    }
    list.push(items[i]);
  }
  if (!list.length) {
    return;
  }
  var first = list[0];
  var last = list[list.length - 1];
  if (ev.shiftKey && document.activeElement === first) {
    ev.preventDefault();
    last.focus();
  } else if (!ev.shiftKey && document.activeElement === last) {
    ev.preventDefault();
    first.focus();
  }
}

var approvalHistoryShown = 0;
var approvalHistoryAgent = "";

function approvalPageSize(list) {
  var n = parseInt(list.getAttribute("data-page") || "8", 10);
  if (!n || n < 1) return 8;
  return n;
}

function rememberApprovalAgent(list) {
  var pane = document.getElementById("approvals-pane");
  var agent = pane ? (pane.getAttribute("data-agent") || "") : "";
  var page = approvalPageSize(list);
  if (agent !== approvalHistoryAgent) {
    approvalHistoryAgent = agent;
    approvalHistoryShown = page;
  }
  if (approvalHistoryShown < page) approvalHistoryShown = page;
  return page;
}

function filterApprovals() {
  var filter = document.getElementById("approval-filter");
  var list = document.getElementById("approval-earlier");
  if (!list) return;
  rememberApprovalAgent(list);
  var q = filter ? (filter.value || "").trim().toLowerCase() : "";
  var rows = list.querySelectorAll("[data-find]");
  var matched = 0;
  var visible = 0;
  for (var i = 0; i < rows.length; i++) {
    var hit = q === "" || (rows[i].getAttribute("data-find") || "").indexOf(q) !== -1;
    if (!hit) {
      rows[i].hidden = true;
      continue;
    }
    matched++;
    if (q === "" && visible >= approvalHistoryShown) {
      rows[i].hidden = true;
      continue;
    }
    rows[i].hidden = false;
    visible++;
  }
  var days = list.querySelectorAll(".appr-day");
  for (var d = 0; d < days.length; d++) {
    var cards = days[d].querySelectorAll("[data-find]");
    var any = false;
    for (var c = 0; c < cards.length; c++) {
      if (!cards[c].hidden) any = true;
    }
    days[d].hidden = !any;
  }
  var empty = document.getElementById("approval-filter-empty");
  if (empty) empty.hidden = q === "" || matched > 0;
  var more = document.getElementById("approval-earlier-more");
  var note = document.getElementById("approval-earlier-count");
  var clipped = q === "" && matched > visible;
  if (more) more.hidden = !clipped;
  if (note) {
    note.hidden = !clipped;
    if (clipped) note.textContent = "Showing " + visible + " of " + matched;
  }
}

document.addEventListener("input", function (ev) {
  if (ev.target && ev.target.closest && ev.target.closest("#composer")) {
    saveDraft();
  }
  if (ev.target && ev.target.id === "approval-filter") filterApprovals();
});

document.addEventListener("search", function (ev) {
  if (ev.target && ev.target.id === "approval-filter") filterApprovals();
});

document.addEventListener("htmx:oobAfterSwap", function (ev) {
  var t = ev.detail && ev.detail.target;
  if (t && t.id === "toasts") {
    armToasts(t);
  }
});

document.addEventListener("htmx:afterSettle", function (ev) {
  var t = ev.detail && ev.detail.target;
  if (t && t.closest && t.closest(".pending")) return;
  filterApprovals();
  armToasts();
  watchSettings();
  watchUpdateWait();
  stripNotice();
  scrollSettingsHash();
});

document.addEventListener("click", function (ev) {
  var more = ev.target && ev.target.closest && ev.target.closest("#approval-earlier-more");
  if (!more) return;
  var list = document.getElementById("approval-earlier");
  if (!list) return;
  ev.preventDefault();
  var page = rememberApprovalAgent(list);
  approvalHistoryShown += page;
  filterApprovals();
});


document.addEventListener("click", function (ev) {
  var opener = ev.target.closest && ev.target.closest("[data-open-panel], [data-panel-toggle], [data-panel-tab]");
  if (opener) {
    lastPanelTrigger = opener;
  }
  var tog = ev.target.closest && ev.target.closest("[data-panel-toggle]");
  if (tog && panelOpen()) {
    ev.preventDefault();
    ev.stopPropagation();
    closeAgentPanel();
    return;
  }
  var shut = ev.target.closest && ev.target.closest("[data-close-panel]");
  if (shut) {
    ev.preventDefault();
    closeAgentPanel();
    return;
  }
  var dismiss = ev.target.closest && ev.target.closest("[data-dismiss-toast]");
  if (dismiss) {
    ev.preventDefault();
    var toast = dismiss.closest(".toast");
    if (toast) {
      toast.remove();
    }
    return;
  }
  var settings = ev.target.closest && ev.target.closest("[data-sclose]");
  if (settings) {
    ev.preventDefault();
    closeSettings();
  }
}, true);

document.addEventListener("submit", function (ev) {
  var form = ev.target;
  if (!form || !form.getAttribute) {
    return;
  }
  var bot = form.getAttribute("data-share-bot");
  if (!bot) {
    return;
  }
  var names = [];
  form.querySelectorAll("input[data-share-name]:checked").forEach(function (box) {
    var name = box.getAttribute("data-share-name");
    if (name) {
      names.push(name);
    }
  });
  if (!names.length) {
    return;
  }
  var who = names[0];
  if (names.length > 1) {
    var last = names[names.length - 1];
    who = names.slice(0, -1).join(", ") + (names.length > 2 ? ", and " : " and ") + last;
  }
  var line = "Share " + bot + " and its whole chat with " + who + "? They can read every message and send new ones. Their messages use your machine, including waking it. Secrets and files stay with you.";
  if (!window.confirm(line)) {
    ev.preventDefault();
  }
}, true);

document.addEventListener("keydown", trapPanelTab);

document.addEventListener("DOMContentLoaded", function () {
  // app.js is in the head, so a call at parse time runs before body exists
  // and misses data-shared. A shared chat would then open the creator tab.
  bootPanel();
  openDefaultPanel();
  rememberView();
  restoreDraft();
  scrollChatBottom();
  var form = document.getElementById("composer");
  if (form && form.getAttribute("data-agent-id")) {
    sessionSet("castbot.lastAgent", form.getAttribute("data-agent-id"));
  }
  var tog = document.querySelector("[data-panel-toggle]");
  if (tog && !panelOpen()) {
    var tab = onGroupChat() ? "group" : (sharedChat() ? "share" : agentPanelTab());
    var url = new URL(tog.getAttribute("href"), location.origin);
    url.searchParams.set("panel", tab);
    var next = url.pathname + url.search;
    tog.setAttribute("href", next);
    tog.setAttribute("hx-get", next);
  }
  armPanelLinks();
  armToasts();
  filterApprovals();
  watchUpdateWait();
  stripNotice();
  scrollSettingsHash();
  syncPanelChrome(document.getElementById("agent-panel"));
  bindGroupSetup(document);
  watchSettings();
  if (location.hash === "#replace-open" || location.hash === "#replace-hint") {
    var opener = document.getElementById(location.hash.slice(1));
    if (opener) {
      opener.focus();
    }
  }
  if (document.body && document.body.getAttribute("data-agent")) {
    window.setInterval(function () {
      if (document.hidden) {
        return;
      }
      var agent = document.body.getAttribute("data-agent");
      if (!agent) {
        return;
      }
      fetch("/approvals/live?agent=" + encodeURIComponent(agent), { credentials: "same-origin", headers: { Accept: "text/html" } })
        .then(function (res) { return res.text(); })
        .then(function (html) {
          if (!html || html.indexOf("s19toast") < 0) {
            return;
          }
          var box = document.getElementById("toasts");
          if (!box) {
            return;
          }
          box.insertAdjacentHTML("beforeend", html);
          armToasts(box);
        })
        .catch(function () {});
    }, 8000);
  }
});

function chatPollURL() {
  var poll = document.getElementById("chat-poll");
  var msgs = document.getElementById("msgs");
  if (!poll || !msgs) {
    return "";
  }
  var base = poll.getAttribute("hx-get") || "";
  var path = base.split("?")[0];
  if (!path) {
    return "";
  }
  var params = new URLSearchParams();
  // An out-of-band insert sits before the run, so the last m- node in the
  // page can be older than the line just applied. The cursor is that line.
  var since = poll.getAttribute("data-since") || "";
  if (!since && base.indexOf("?") >= 0) {
    since = new URLSearchParams(base.slice(base.indexOf("?") + 1)).get("since") || "";
  }
  if (since) {
    params.set("since", since);
  }
  var run = msgs.querySelector(".pending[id^=run-]");
  if (run && document.getElementById(run.id)) {
    params.set("run", run.id.slice(4));
  }
  var q = params.toString();
  return q ? path + "?" + q : path;
}

function noteFeedCursor(detail) {
  var poll = document.getElementById("chat-poll");
  if (!poll || !detail || typeof detail.serverResponse !== "string") {
    return;
  }
  var box = document.createElement("div");
  box.innerHTML = detail.serverResponse;
  var nodes = box.querySelectorAll("[id^=m-]");
  var newest = "";
  for (var i = 0; i < nodes.length; i++) {
    if (!document.getElementById(nodes[i].id)) {
      newest = nodes[i].id.slice(2);
    }
  }
  if (newest) {
    poll.setAttribute("data-since", newest);
  }
}

function trimChatFeed(detail) {
  if (!detail || typeof detail.serverResponse !== "string" || detail.serverResponse.indexOf("id=") < 0) {
    return;
  }
  var box = document.createElement("div");
  box.innerHTML = detail.serverResponse;
  var changed = false;
  function walk(node) {
    if (!node || node.nodeType !== 1) {
      return;
    }
    var id = node.id || "";
    if ((id.indexOf("m-") === 0 || id.indexOf("run-") === 0) && document.getElementById(id)) {
      node.parentNode.removeChild(node);
      changed = true;
      return;
    }
    var oob = node.getAttribute("hx-swap-oob") || "";
    if (oob.indexOf("beforebegin:#run-") === 0) {
      var target = oob.slice("beforebegin:#".length);
      if (!document.getElementById(target)) {
        node.removeAttribute("hx-swap-oob");
        changed = true;
      }
    }
    var kids = Array.prototype.slice.call(node.children);
    for (var i = 0; i < kids.length; i++) {
      walk(kids[i]);
    }
  }
  var top = Array.prototype.slice.call(box.children);
  for (var i = 0; i < top.length; i++) {
    walk(top[i]);
  }
  if (changed) {
    detail.serverResponse = box.innerHTML;
  }
}

document.addEventListener("DOMContentLoaded", function () {
  document.body.addEventListener("htmx:configRequest", function (ev) {
    var elt = ev.detail && ev.detail.elt;
    if (!elt) {
      return;
    }
    if (elt.id === "chat-poll") {
      var pollURL = chatPollURL();
      if (pollURL) {
        ev.detail.path = pollURL;
      }
    }
    if (elt.hasAttribute("data-panel-nested")) {
      elt.setAttribute("data-hist-now", "push");
    } else if (elt.hasAttribute("data-panel-tab") || elt.hasAttribute("data-open-panel")) {
      elt.setAttribute("data-hist-now", panelOpen() ? "replace" : "push");
    }
  });
  document.body.addEventListener("htmx:beforeSwap", function (ev) {
    var target = ev.detail && ev.detail.target;
    var xhr = ev.detail && ev.detail.xhr;
    if (target && (target.id === "chat-col" || target.id === "update") && xhr && (xhr.status === 400 || xhr.status === 409 || xhr.status === 422 || xhr.status === 502)) {
      var ct = (xhr.getResponseHeader && xhr.getResponseHeader("Content-Type")) || "";
      var body = xhr.responseText || "";
      if (ct.indexOf("text/html") >= 0 && !/^\s*<!doctype/i.test(body) && body.indexOf("<html") < 0) {
        ev.detail.shouldSwap = true;
        ev.detail.isError = false;
      }
    }
    if (target && target.id === "msgs") {
      noteFeedCursor(ev.detail);
      trimChatFeed(ev.detail);
    }
    if (!target || target.id !== "stage") {
      return;
    }
    var xhr = ev.detail.xhr;
    var text = (xhr && xhr.responseText) || "";
    var req = window.__castbotSwitch;
    var got = "";
    try {
      if (xhr && xhr.responseURL) {
        var u = new URL(xhr.responseURL);
        got = u.pathname + u.search;
      }
    } catch (err) {}
    if (req && got && got !== req.url) {
      ev.preventDefault();
      return;
    }
    if (/^<!doctype/i.test(text) || text.indexOf("<html") >= 0) {
      ev.preventDefault();
      if (req && req.url) {
        location.assign(req.url);
      }
    }
  });
  document.body.addEventListener("htmx:responseError", function (ev) {
    var target = ev.detail && ev.detail.target;
    if (!target || target.id !== "stage") {
      return;
    }
    var req = window.__castbotSwitch;
    if (req && req.url) {
      location.assign(req.url);
    }
  });
  document.body.addEventListener("htmx:afterSwap", function (ev) {
    var target = ev.detail && ev.detail.target;
    if (target && target.closest && target.closest(".pending")) return;
    if (target && (target.id === "msgs" || (target.closest && target.closest("#msgs")))) {
      var poll = document.getElementById("chat-poll");
      if (poll) {
        var next = chatPollURL();
        if (next) {
          poll.setAttribute("hx-get", next);
        }
      }
    }
    if (target && target.id === "stage") {
      var req = window.__castbotSwitch;
      if (req && req.url) {
        if (req.push) {
          history.pushState({ castbotPanel: true }, "", req.url);
        }
        try {
          var next = new URL(req.url, location.origin);
          window.__castbotShown = next.pathname;
          var panelName = next.searchParams.get("panel");
          if (panelName) {
            storeSet("castbot.panel", "open");
            if (keepPanelTab(panelName)) {
              storeSet("castbot.panelTab", panelName);
            }
          }
        } catch (err) {}
        markSidebar(window.__castbotShown);
      }
      settleSwitchedChat();
      return;
    }
    if (!target || target.id !== "agent-panel") {
      return;
    }
    // outerHTML leaves detail.target on the detached placeholder.
    // The pane class is restored on settle, so chrome is synced again then.
    var panel = document.getElementById("agent-panel");
    syncPanelChrome(panel);
    armPanelLinks(panel);
    bindGroupSetup(panel);
    var elt = ev.detail.requestConfig && ev.detail.requestConfig.elt;
    var mode = elt && elt.getAttribute("data-hist-now");
    var href = elt && (elt.getAttribute("href") || elt.getAttribute("hx-get"));
    if (href && mode === "push") {
      history.pushState({ castbotPanel: true }, "", href);
    } else if (href && mode === "replace") {
      history.replaceState({ castbotPanel: true }, "", href);
    }
    var panelName = new URL(href || location.href, location.origin).searchParams.get("panel");
    if (panelName) {
      storeSet("castbot.panel", "open");
      if (keepPanelTab(panelName)) {
        storeSet("castbot.panelTab", panelName);
      }
    }
    rememberView();
    focusPanelTab(panel);
  });
  document.body.addEventListener("htmx:afterSettle", function (ev) {
    var target = ev.detail && ev.detail.target;
    if (!target || target.id !== "agent-panel") {
      return;
    }
    syncPanelChrome(document.getElementById("agent-panel"));
    window.requestAnimationFrame(function () {
      window.requestAnimationFrame(function () {
        window.__castbotPanelPending = false;
      });
    });
  });
  document.body.addEventListener("htmx:afterRequest", function (ev) {
    var elt = ev.detail && ev.detail.elt;
    if (elt && elt.id === "composer" && ev.detail.successful) {
      var key = draftKey();
      if (key) {
        sessionSet(key, "");
      }
    }
  });
});

window.addEventListener("popstate", function () {
  var shown = window.__castbotShown || "";
  if (location.pathname !== shown && document.getElementById("stage")) {
    var open = new URLSearchParams(location.search).get("panel");
    if (open || panelOpen()) {
      switchChat(location.pathname + location.search + location.hash, true);
      return;
    }
    location.reload();
    return;
  }
  var panel = new URLSearchParams(location.search).get("panel");
  if (!panel) {
    hidePanel();
    restoreFocus();
    return;
  }
  if (window.htmx) {
    window.htmx.ajax("GET", location.pathname + location.search, { target: "#agent-panel", swap: "outerHTML" });
  }
});

document.addEventListener("click", function (ev) {
  if (ev.defaultPrevented || ev.button !== 0) {
    return;
  }
  if (ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey) {
    return;
  }
  var link = ev.target && ev.target.closest && ev.target.closest("a");
  if (!link || !link.closest(".sb")) {
    return;
  }
  if (link.getAttribute("target") || link.hasAttribute("download")) {
    return;
  }
  if (!panelOpen() || !document.getElementById("stage")) {
    return;
  }
  var dest = agentSwitchURL(link);
  if (!dest) {
    return;
  }
  ev.preventDefault();
  if (dest === location.pathname + location.search) {
    return;
  }
  switchChat(dest, false);
}, true);

function armWaitButton(btn) {
  if (!btn || (btn.tagName !== "BUTTON" && btn.tagName !== "INPUT")) {
    return;
  }
  if (btn.getAttribute("data-wait-on") === "1") {
    return;
  }
  btn.setAttribute("data-wait-on", "1");
  btn.classList.add("is-wait");
  btn.setAttribute("aria-busy", "true");
  var label = btn.getAttribute("data-wait");
  if (label && !(btn.querySelector && btn.querySelector("svg"))) {
    btn.setAttribute("data-wait-label", btn.textContent);
    btn.textContent = label;
  }
}

function clearWaitButtons(root) {
  if (!root) {
    return;
  }
  var nodes = [];
  if (root.getAttribute && root.getAttribute("data-wait-on") === "1") {
    nodes.push(root);
  }
  if (root.querySelectorAll) {
    root.querySelectorAll("[data-wait-on]").forEach(function (node) {
      nodes.push(node);
    });
  }
  var form = root.tagName === "FORM" ? root : null;
  if (form && form.id) {
    document.querySelectorAll('[form="' + form.id + '"][data-wait-on]').forEach(function (node) {
      nodes.push(node);
    });
  }
  nodes.forEach(function (btn) {
    btn.removeAttribute("data-wait-on");
    btn.classList.remove("is-wait");
    btn.removeAttribute("aria-busy");
    if (btn.hasAttribute("data-wait-label")) {
      btn.textContent = btn.getAttribute("data-wait-label");
      btn.removeAttribute("data-wait-label");
    }
  });
}

document.addEventListener("submit", function (ev) {
  var form = ev.target;
  if (!form || form.tagName !== "FORM") {
    return;
  }
  var btn = ev.submitter;
  if (!btn && form.id) {
    btn = document.querySelector('button[form="' + form.id + '"]');
  }
  if (!btn) {
    btn = form.querySelector("button[type=submit], input[type=submit]");
  }
  armWaitButton(btn);
}, true);

document.addEventListener("htmx:afterRequest", function (ev) {
  var elt = ev.detail && ev.detail.elt;
  if (elt) {
    clearWaitButtons(elt);
  }
});

function stripNotice() {
  if (!location.search || location.search.indexOf("notice=") < 0) {
    return;
  }
  var url = new URL(location.href);
  if (!url.searchParams.has("notice")) {
    return;
  }
  url.searchParams.delete("notice");
  var next = url.pathname;
  var query = url.searchParams.toString();
  if (query) {
    next += "?" + query;
  }
  history.replaceState(null, "", next + url.hash);
}

function scrollSettingsHash() {
  if (location.pathname !== "/settings" || !location.hash) {
    return;
  }
  var el = document.getElementById(location.hash.slice(1));
  var main = document.getElementById("chat-col");
  if (!el || !main || !main.contains(el)) {
    return;
  }
  main.scrollTop = el.getBoundingClientRect().top - main.getBoundingClientRect().top + main.scrollTop;
}

var updateWaitTimer = 0;

function watchUpdateWait() {
  var root = document.querySelector("[data-update-wait]");
  if (!root || root.getAttribute("data-armed") === "1") {
    return;
  }
  root.setAttribute("data-armed", "1");
  if (updateWaitTimer) {
    window.clearTimeout(updateWaitTimer);
    updateWaitTimer = 0;
  }
  var from = root.getAttribute("data-from") || "";
  var same = 0;
  var errors = 0;
  var streak = 0;
  var sawDown = false;
  var stopped = false;
  function stop() {
    stopped = true;
  }
  function tick() {
    if (stopped || !document.body.contains(root)) {
      return;
    }
    fetch("/settings/update/ready?from=" + encodeURIComponent(from), {
      credentials: "same-origin",
      headers: { Accept: "text/html" }
    }).then(function (res) {
      if (!res.ok) {
        throw new Error("status");
      }
      return res.text();
    }).then(function (html) {
      if (stopped || !document.body.contains(root)) {
        return;
      }
      var doc = new DOMParser().parseFromString(html, "text/html");
      var state = doc.querySelector("[data-state]");
      var kind = state ? state.getAttribute("data-state") : "";
      if (kind === "ready") {
        stop();
        var section = doc.getElementById("update");
        var current = document.getElementById("update");
        if (section && current) {
          current.replaceWith(document.importNode(section, true));
          var box = document.getElementById("toasts");
          var flashes = doc.querySelectorAll(".toast.flash");
          for (var i = 0; i < flashes.length; i++) {
            if (box) {
              box.appendChild(document.importNode(flashes[i], true));
            }
          }
          if (box) {
            armToasts(box);
          }
          var next = document.getElementById("update");
          if (window.htmx && next) {
            window.htmx.process(next);
          }
          return;
        }
        location.assign("/settings?notice=updated#update");
        return;
      }
      if (kind === "wait") {
        streak = 0;
        same += 1;
        if (sawDown || same >= 150) {
          showUpdateWait(root, "fail");
          stop();
          return;
        }
        updateWaitTimer = window.setTimeout(tick, 2000);
        return;
      }
      throw new Error("body");
    }).catch(function () {
      if (stopped || !document.body.contains(root)) {
        return;
      }
      errors += 1;
      streak += 1;
      if (streak >= 2) {
        sawDown = true;
        showUpdateWait(root, "down");
      }
      if (errors >= 90) {
        showUpdateWait(root, "fail");
        stop();
        return;
      }
      updateWaitTimer = window.setTimeout(tick, 2000);
    });
  }
  updateWaitTimer = window.setTimeout(tick, 1500);
}

function showUpdateWait(root, kind) {
  var line = root.querySelector(".wait-line");
  var sub = root.querySelector(".wait-sub");
  var down = root.querySelector(".wait-down");
  var fail = root.querySelector(".wait-fail");
  var back = root.querySelector(".wait-back");
  if (line) {
    line.hidden = kind === "down" || kind === "fail";
  }
  if (sub) {
    sub.hidden = kind === "down" || kind === "fail";
  }
  if (down) {
    down.hidden = kind !== "down";
  }
  if (fail) {
    fail.hidden = kind !== "fail";
  }
  if (back) {
    back.hidden = kind !== "fail";
  }
}

function updateWaitMarkup(from) {
  var safe = String(from || "").replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;");
  return '<section class="card" id="update" aria-labelledby="s-up" data-update-wait data-from="' + safe + '">' +
    '<div class="card-h"><h3 id="s-up">Update</h3></div>' +
    '<div class="set-wait" role="status"><span class="spin" aria-hidden="true"></span><div class="grow">' +
    '<p class="wait-line">Installing the update. castbot will restart.</p>' +
    '<p class="fineprint wait-sub">This page stays open and comes back when castbot is ready.</p>' +
    '<p class="fineprint wait-down" hidden>castbot is restarting. This page comes back when it is ready.</p>' +
    '<p class="fineprint wait-fail" hidden>The update did not finish. The release is still ready.</p>' +
    '</div></div>' +
    '<a class="btn sm wait-back" href="/settings" hidden hx-get="/settings" hx-target="#chat-col" hx-swap="innerHTML" hx-push-url="/settings">Back to settings</a>' +
    '</section>';
}

function onUpdateTransportError(ev) {
  var elt = ev.detail && ev.detail.elt;
  var form = elt && elt.tagName === "FORM" ? elt : (elt && elt.closest && elt.closest("form"));
  if (!form || form.getAttribute("action") !== "/settings/update/apply") {
    return;
  }
  var xhr = ev.detail && ev.detail.xhr;
  if (xhr && xhr.status) {
    return;
  }
  var current = document.getElementById("update");
  if (!current) {
    return;
  }
  current.outerHTML = updateWaitMarkup(form.getAttribute("data-from") || "");
  watchUpdateWait();
  if (window.htmx) {
    var next = document.getElementById("update");
    if (next) {
      window.htmx.process(next);
    }
  }
}

document.addEventListener("htmx:sendError", onUpdateTransportError);
document.addEventListener("htmx:responseError", onUpdateTransportError);

(function () {
  var activeStop = null;

  function speechCtor() {
    return window.SpeechRecognition || window.webkitSpeechRecognition || null;
  }

  function mediaRecorderSupported() {
    return !!(navigator.mediaDevices && navigator.mediaDevices.getUserMedia && window.MediaRecorder);
  }

  function appendTranscript(form, text) {
    var ta = form && form.querySelector('textarea[name="body"]');
    if (!ta) return;
    var clean = String(text || "").replace(/\s+/g, " ").trim();
    if (!clean) return;
    var cur = ta.value || "";
    var sep = cur.length > 0 && !/\s$/.test(cur) ? " " : "";
    var next = cur + sep + clean;
    if (next.length > 8000) {
      next = next.slice(0, 8000);
    }
    ta.value = next;
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    ta.focus();
  }

  function setVoiceUI(btn, statusEl, recording, label) {
    if (btn) {
      btn.classList.toggle("recording", !!recording);
      btn.setAttribute("aria-pressed", recording ? "true" : "false");
      btn.setAttribute("aria-label", recording ? "Stop dictation" : "Dictate message");
      btn.setAttribute("title", recording ? "Stop dictation" : "Dictate message");
    }
    if (statusEl) {
      if (label) {
        statusEl.textContent = label;
        statusEl.hidden = false;
      } else {
        statusEl.textContent = "";
        statusEl.hidden = true;
      }
    }
  }

  function initVoiceButtons(root) {
    var scope = root || document;
    var buttons = scope.querySelectorAll ? scope.querySelectorAll("[data-voice-btn]") : [];
    var hasNative = !!speechCtor();
    var hasMedia = mediaRecorderSupported();
    for (var i = 0; i < buttons.length; i++) {
      var btn = buttons[i];
      var fallbackURL = btn.getAttribute("data-transcribe-url") || "";
      if (hasNative || (fallbackURL && hasMedia)) {
        btn.hidden = false;
        btn.disabled = false;
      } else {
        btn.hidden = true;
      }
    }
  }

  function startNativeSpeech(btn, statusEl, form) {
    var Ctor = speechCtor();
    if (!Ctor) return;
    var rec = new Ctor();
    rec.continuous = true;
    rec.interimResults = true;
    rec.lang = document.documentElement.lang || navigator.language || "en-US";
    var stopped = false;
    function finish() {
      if (stopped) return;
      stopped = true;
      activeStop = null;
      setVoiceUI(btn, statusEl, false, "");
    }
    activeStop = function () {
      try { rec.stop(); } catch (_) {}
      finish();
    };
    setVoiceUI(btn, statusEl, true, "Listening...");
    rec.onresult = function (ev) {
      var finals = [];
      for (var i = ev.resultIndex; i < ev.results.length; i++) {
        var r = ev.results[i];
        if (r && r.isFinal && r[0] && r[0].transcript) {
          finals.push(r[0].transcript);
        }
      }
      if (finals.length > 0) {
        appendTranscript(form, finals.join(" "));
      }
    };
    rec.onerror = function (ev) {
      var msg = (ev && ev.error === "not-allowed") ? "Microphone permission denied." : "Dictation stopped.";
      finish();
      setVoiceUI(btn, statusEl, false, msg);
      setTimeout(function () { setVoiceUI(btn, statusEl, false, ""); }, 3500);
    };
    rec.onend = finish;
    try {
      rec.start();
    } catch (_) {
      finish();
    }
  }

  function startClipFallback(btn, statusEl, form, url) {
    if (!mediaRecorderSupported()) return;
    setVoiceUI(btn, statusEl, true, "Listening...");
    var stopped = false;
    var startedAt = Date.now();
    var chunks = [];
    var streamRef = null;
    var recorder = null;
    var timer = null;

    function cleanupStream() {
      if (timer) { clearTimeout(timer); timer = null; }
      if (streamRef) {
        var tracks = streamRef.getTracks();
        for (var i = 0; i < tracks.length; i++) { tracks[i].stop(); }
        streamRef = null;
      }
    }

    activeStop = function () {
      if (stopped) return;
      stopped = true;
      activeStop = null;
      if (recorder && recorder.state === "recording") {
        try { recorder.stop(); } catch (_) {}
      } else {
        cleanupStream();
        setVoiceUI(btn, statusEl, false, "");
      }
    };

    navigator.mediaDevices.getUserMedia({ audio: true }).then(function (stream) {
      if (stopped) {
        var tr = stream.getTracks();
        for (var i = 0; i < tr.length; i++) { tr[i].stop(); }
        return;
      }
      streamRef = stream;
      var mimeType = "";
      var candidates = ["audio/webm;codecs=opus", "audio/webm", "audio/ogg;codecs=opus", "audio/mp4"];
      for (var c = 0; c < candidates.length; c++) {
        if (window.MediaRecorder.isTypeSupported && window.MediaRecorder.isTypeSupported(candidates[c])) {
          mimeType = candidates[c];
          break;
        }
      }
      recorder = mimeType ? new window.MediaRecorder(stream, { mimeType: mimeType }) : new window.MediaRecorder(stream);
      recorder.ondataavailable = function (ev) {
        if (ev.data && ev.data.size > 0) chunks.push(ev.data);
      };
      recorder.onstop = function () {
        cleanupStream();
        if (chunks.length === 0) {
          setVoiceUI(btn, statusEl, false, "");
          return;
        }
        var blobType = recorder.mimeType || mimeType || "audio/webm";
        var blob = new Blob(chunks, { type: blobType });
        if (blob.size > 3 * 1024 * 1024) {
          setVoiceUI(btn, statusEl, false, "Clip too large (max 3 MiB).");
          setTimeout(function () { setVoiceUI(btn, statusEl, false, ""); }, 3500);
          return;
        }
        var csrfInput = form && form.querySelector('input[name="csrf"]');
        var fd = new FormData();
        if (csrfInput) fd.append("csrf", csrfInput.value);
        fd.append("duration_sec", String(Math.min(60, Math.max(1, Math.round((Date.now() - startedAt) / 1000)))));
        fd.append("audio", blob, "clip.webm");
        setVoiceUI(btn, statusEl, false, "Transcribing...");
        fetch(url, { method: "POST", body: fd, credentials: "same-origin" })
          .then(function (res) { return res.json().then(function (data) { return { ok: res.ok, data: data }; }); })
          .then(function (out) {
            if (out.ok && out.data && out.data.text) {
              appendTranscript(form, out.data.text);
              setVoiceUI(btn, statusEl, false, "");
            } else {
              var errMsg = (out.data && out.data.error) || "Could not transcribe audio.";
              setVoiceUI(btn, statusEl, false, errMsg);
              setTimeout(function () { setVoiceUI(btn, statusEl, false, ""); }, 3500);
            }
          })
          .catch(function () {
            setVoiceUI(btn, statusEl, false, "Transcription failed.");
            setTimeout(function () { setVoiceUI(btn, statusEl, false, ""); }, 3500);
          });
      };
      recorder.start();
      timer = setTimeout(function () {
        if (activeStop) activeStop();
      }, 60000);
    }).catch(function () {
      stopped = true;
      activeStop = null;
      cleanupStream();
      setVoiceUI(btn, statusEl, false, "Microphone permission denied.");
      setTimeout(function () { setVoiceUI(btn, statusEl, false, ""); }, 3500);
    });
  }

  document.addEventListener("click", function (ev) {
    var btn = ev.target && ev.target.closest ? ev.target.closest("[data-voice-btn]") : null;
    if (!btn) return;
    ev.preventDefault();
    if (activeStop) {
      activeStop();
      return;
    }
    var form = btn.closest("form");
    var statusEl = form ? form.querySelector(".voice-status") : null;
    if (speechCtor()) {
      startNativeSpeech(btn, statusEl, form);
      return;
    }
    var fallbackURL = btn.getAttribute("data-transcribe-url") || "";
    if (fallbackURL && mediaRecorderSupported()) {
      startClipFallback(btn, statusEl, form, fallbackURL);
    }
  });

  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape" && activeStop) {
      activeStop();
    }
  });

  initVoiceButtons(document);
  document.addEventListener("DOMContentLoaded", function () { initVoiceButtons(document); });
  document.addEventListener("htmx:afterSwap", function (ev) {
    var target = ev.detail && ev.detail.target;
    if (target && target.closest && target.closest(".pending")) return;
    initVoiceButtons(target || document);
  });
})();
