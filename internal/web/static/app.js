// FodyCloud dashboard behaviour (the CSP forbids inline scripts).
//
// Logs refresh through htmx polling. A swap replaces the log's content (or
// the whole element), which would send the reader back to the top. Here each
// log keeps its place: if the reader was at the bottom it follows new output,
// otherwise it stays where it was and offers "Jump to latest".
//
// A running deployment's log is pushed by the server instead (server-sent
// events, pre[data-log-stream]); its polling is suppressed while the stream
// works, and comes back if streaming fails.
(function () {
  "use strict";
  var NEAR = 24; // px from the bottom that still counts as "at the bottom"
  var saved = {};
  var noStream = !window.EventSource; // set when streaming keeps failing

  function atBottom(pre) { return pre.scrollHeight - pre.scrollTop - pre.clientHeight <= NEAR; }
  function toBottom(pre) { pre.scrollTop = pre.scrollHeight; }
  function boxOf(el) { return el.closest("[data-log-box]") || el.querySelector("[data-log-box]"); }
  function logsIn(el) {
    var list = Array.prototype.slice.call(el.querySelectorAll("pre.log[data-log]"));
    if (el.matches("pre.log[data-log]")) list.push(el);
    return list;
  }
  function find(key) {
    var all = document.querySelectorAll("pre.log[data-log]");
    for (var i = 0; i < all.length; i++) if (all[i].dataset.log === key) return all[i];
    return null;
  }

  // Shows "Jump to latest" when the reader has scrolled up.
  function update(pre) {
    var box = pre.closest("[data-log-box]");
    var jump = box && box.querySelector("[data-log-jump]");
    if (!jump) return;
    var bottom = atBottom(pre);
    jump.hidden = bottom;
    if (bottom) box.removeAttribute("data-new-output");
    jump.textContent = box.hasAttribute("data-new-output") ? "New output ↓" : "Jump to latest ↓";
  }

  function init(root) {
    logsIn(root).forEach(function (pre) {
      if (pre.dataset.ready) return;
      pre.dataset.ready = "1";
      toBottom(pre); // the newest lines matter most
      update(pre);
      if (pre.dataset.logStream) follow(pre);
    });
    root.querySelectorAll("[data-log-box] [data-js]").forEach(function (b) { b.hidden = false; });
    root.querySelectorAll("[data-log-jump]").forEach(function (b) { b.hidden = true; });
    logsIn(root).forEach(update);
  }

  document.addEventListener("htmx:before:swap", function (e) {
    var target = e.detail.ctx && e.detail.ctx.target;
    if (!target) return;
    logsIn(target).forEach(function (pre) {
      saved[pre.dataset.log] = { top: pre.scrollTop, bottom: atBottom(pre), height: pre.scrollHeight };
    });
  });

  // Adds output to a log, following it if the reader is at the bottom.
  function append(pre, text) {
    var bottom = atBottom(pre);
    pre.appendChild(document.createTextNode(text));
    if (bottom) {
      toBottom(pre);
    } else {
      var box = pre.closest("[data-log-box]");
      if (box) box.setAttribute("data-new-output", "");
    }
    update(pre);
  }

  // Follows a running deployment's log. EventSource reconnects by itself
  // (the server ends each connection after ~50 s) and resumes from the last
  // event's offset. At the end, the partial is reloaded to show the result.
  function follow(pre) {
    if (noStream || pre.dataset.streaming) return;
    var box = pre.closest("[data-log-box]");
    var wrap = box && box.parentElement;
    var status = wrap && wrap.querySelector("[data-log-status]");
    var es = new EventSource(pre.dataset.logStream);
    var failures = 0, pending = "";
    pre.dataset.streaming = "1";
    if (box) box.setAttribute("data-streaming", "");
    function stop() {
      es.close();
      delete pre.dataset.streaming;
      if (box) box.removeAttribute("data-streaming");
    }
    es.addEventListener("open", function () { failures = 0; });
    es.addEventListener("log", function (e) {
      if (!pre.isConnected) { stop(); return; }
      if (box && box.hasAttribute("data-paused")) { pending += e.data; return; }
      if (pending) { e = { data: pending + e.data }; pending = ""; }
      append(pre, e.data);
    });
    es.addEventListener("status", function (e) {
      if (status) { status.textContent = e.data; status.className = "status " + e.data; }
    });
    es.addEventListener("end", function () {
      stop();
      var url = wrap && wrap.getAttribute("hx-get");
      if (url && window.htmx) htmx.ajax("GET", url, { target: wrap, swap: "outerHTML" });
    });
    es.addEventListener("error", function () {
      // Each ~50 s window ends with an error event before reconnecting; give
      // up only when it fails repeatedly without receiving anything.
      if (++failures >= 5 || es.readyState === EventSource.CLOSED) {
        stop();
        noStream = true; // back to polling for this page
      }
    });
    if (box) box.addEventListener("fc:resume", function () {
      if (pending) { append(pre, pending); pending = ""; }
    });
  }

  document.addEventListener("htmx:after:settle", function () {
    Object.keys(saved).forEach(function (key) {
      var s = saved[key], pre = find(key);
      delete saved[key];
      if (!pre) return;
      pre.dataset.ready = "1";
      if (s.bottom) {
        toBottom(pre);
      } else {
        pre.scrollTop = s.top;
        if (pre.scrollHeight > s.height) {
          var box = pre.closest("[data-log-box]");
          if (box) box.setAttribute("data-new-output", "");
        }
      }
      update(pre);
    });
  });

  document.addEventListener("htmx:after:process", function (e) { init(e.target); });

  // Polling: paused and streamed logs skip their requests, and so does every
  // poll (hx-trigger "every …") while the tab is hidden: a forgotten tab
  // would otherwise download the same log all day. The next tick after the
  // tab comes back refreshes it. (An hx-trigger filter would need eval,
  // which the CSP forbids.)
  function polls(el) { return /\bevery\b/.test(el.getAttribute("hx-trigger") || ""); }
  document.addEventListener("htmx:before:request", function (e) {
    var src = e.detail.ctx.sourceElement;
    var box = boxOf(src);
    if (box && (box.hasAttribute("data-paused") || box.hasAttribute("data-streaming"))) { e.preventDefault(); return; }
    if (document.hidden && polls(src)) e.preventDefault();
  });
  // A poll sends back the hash of the content it has (the server's
  // FC-Content-Hash): unchanged, the server answers 204 and nothing is
  // downloaded or swapped.
  document.addEventListener("htmx:config:request", function (e) {
    var src = e.detail.ctx.sourceElement;
    if (src.dataset.contentHash && polls(src)) e.detail.ctx.request.headers["FC-Content-Hash"] = src.dataset.contentHash;
  });
  document.addEventListener("htmx:before:response", function (e) {
    var ctx = e.detail.ctx, hash = ctx.response && ctx.response.headers.get("FC-Content-Hash");
    if (hash && ctx.response.status === 200) ctx.sourceElement.dataset.contentHash = hash;
  });

  document.addEventListener("click", function (e) {
    var pause = e.target.closest("[data-log-pause]");
    if (pause) {
      var box = pause.closest("[data-log-box]");
      var paused = box.toggleAttribute("data-paused");
      pause.textContent = paused ? "Resume" : "Pause";
      pause.setAttribute("aria-pressed", paused ? "true" : "false");
      var live = box.querySelector("[data-log-live]");
      if (live) live.classList.toggle("paused", paused);
      if (!paused) box.dispatchEvent(new Event("fc:resume"));
      return;
    }
    var jump = e.target.closest("[data-log-jump]");
    if (jump) {
      var pre = jump.closest("[data-log-box]").querySelector("pre.log");
      jump.closest("[data-log-box]").removeAttribute("data-new-output");
      toBottom(pre);
      update(pre);
    }
  });

  // scroll doesn't bubble: listen in the capture phase.
  document.addEventListener("scroll", function (e) {
    if (e.target.matches && e.target.matches("pre.log[data-log]")) update(e.target);
  }, true);

  // Docs menu: open by default (works without JS), folded on small screens.
  function foldDocsMenu() {
    var menu = document.querySelector("[data-docs-menu]");
    if (menu && window.matchMedia("(max-width: 900px)").matches) menu.open = false;
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", foldDocsMenu);
  else foldDocsMenu();

  // Region picker: time each region's probe (an empty 204 from one of its
  // servers) and preselect the fastest, unless the student already chose.
  // The first request of each pays for DNS and TLS, so the best of the
  // next two counts. Nothing is sent anywhere but to the probes.
  function timeOnce(url) {
    var ctl = window.AbortController ? new AbortController() : null;
    var timer = setTimeout(function () { if (ctl) ctl.abort(); }, 3000);
    var t0 = performance.now();
    return fetch(url, { cache: "no-store", mode: "cors", credentials: "omit", signal: ctl && ctl.signal })
      .then(function (r) {
        clearTimeout(timer);
        if (r.status !== 204) throw new Error("status " + r.status);
        return performance.now() - t0;
      }, function (e) { clearTimeout(timer); throw e; });
  }
  function probe(url) {
    var best = Infinity;
    var keep = function (ms) { best = Math.min(best, ms); };
    return timeOnce(url)
      .then(function () { return timeOnce(url).then(keep); })
      .then(function () { return timeOnce(url).then(keep); })
      .then(function () { return best; }, function () { return best; });
  }
  function pickRegion() {
    var sel = document.querySelector("select[data-region-picker]");
    if (!sel || !window.fetch || !window.performance) return;
    // data-region-chosen: the form came back after an error with the
    // student's own choice, which stays.
    var touched = sel.hasAttribute("data-region-chosen");
    sel.addEventListener("change", function () { touched = true; });
    var opts = Array.prototype.filter.call(sel.options, function (o) { return o.dataset.ping; });
    var hint = sel.parentNode.querySelector("[data-region-hint]");
    var status = null;
    if (hint && opts.length > 1) {
      status = document.createElement("span");
      status.className = "region-closest";
      status.setAttribute("aria-live", "polite");
      status.textContent = "Measuring which region is closest to you… ";
      hint.insertBefore(status, hint.firstChild);
    }
    Promise.all(opts.map(function (o) { return probe(o.dataset.ping); })).then(function (times) {
      var best = -1;
      times.forEach(function (ms, i) { if (isFinite(ms) && (best < 0 || ms < times[best])) best = i; });
      if (best < 0) { if (status) status.textContent = ""; return; }
      var o = opts[best], name = o.textContent;
      opts.forEach(function (opt, i) {
        if (isFinite(times[i])) opt.textContent += " · " + Math.round(times[i]) + " ms" + (i === best ? " (closest)" : "");
      });
      if (!touched) sel.value = o.value;
      if (status) status.textContent = "Closest to you: " + name + ". ";
    }, function () { if (status) status.textContent = ""; });
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", pickRegion);
  else pickRegion();

  // Confirmation before risky actions. A form with data-confirm opens a
  // dialog before it is sent: data-confirm-title, data-confirm (the
  // message) and data-confirm-button (the confirm button's label). With
  // data-confirm-type, the button stays disabled until that word (an app's
  // name, an email) is typed; the form's input[data-confirm-input] then
  // moves into the dialog. Without JS the form shows that input itself, and
  // the server checks it either way. data-confirm-safe: a neutral button
  // (the action can be undone).
  var dialog = null, pending = null;
  function el(tag, attrs, text) {
    var e = document.createElement(tag);
    Object.keys(attrs || {}).forEach(function (k) { e.setAttribute(k, attrs[k]); });
    if (text) e.textContent = text;
    return e;
  }
  function buildDialog() {
    if (dialog) return dialog;
    dialog = el("dialog", { "class": "confirm-dialog", "aria-labelledby": "confirm-title", "aria-describedby": "confirm-message" });
    var form = el("form", { method: "dialog" });
    var title = el("h2", { id: "confirm-title" });
    var msg = el("p", { id: "confirm-message" });
    var label = el("label", { "class": "confirm-type" });
    var said = el("span");
    var input = el("input", { autocomplete: "off", autocapitalize: "off", spellcheck: "false" });
    label.append(said, input);
    var actions = el("div", { "class": "confirm-actions" });
    // The confirm button comes first so Enter in the field confirms (when
    // enabled); CSS shows it last.
    var ok = el("button", { value: "ok", "class": "btn danger" });
    var cancel = el("button", { value: "cancel", "class": "btn ghost" }, "Cancel");
    actions.append(ok, cancel);
    form.append(title, msg, label, actions);
    dialog.append(form);
    document.body.append(dialog);
    input.addEventListener("input", function () {
      ok.disabled = input.value.trim() !== (pending && pending.word);
    });
    dialog.addEventListener("close", function () {
      var p = pending;
      pending = null;
      if (!p) return;
      if (dialog.returnValue === "ok" && (!p.word || input.value.trim() === p.word)) {
        if (p.field) p.field.value = input.value.trim();
        p.form.dataset.confirmed = "1";
        if (p.form.requestSubmit) p.form.requestSubmit(p.submitter && p.submitter.form === p.form ? p.submitter : undefined);
        else p.form.submit();
      } else if (p.submitter) {
        p.submitter.focus();
      }
    });
    dialog.parts = { title: title, msg: msg, label: label, said: said, input: input, ok: ok, cancel: cancel };
    return dialog;
  }
  function ask(form, submitter, text) {
    // data-confirm-type-from names a field of the form whose value must be
    // typed again (the email of the user to suspend, the app to move).
    var from = form.dataset.confirmTypeFrom && form.elements[form.dataset.confirmTypeFrom];
    var word = form.dataset.confirmType || (from && from.value.trim()) || "";
    var field = form.dataset.confirmType ? form.querySelector("[data-confirm-input]") : null;
    var buttonText = form.dataset.confirmButton || (submitter && submitter.textContent.trim()) || "Confirm";
    if (!window.HTMLDialogElement) { // very old browsers: the browser's own prompts
      var yes = word ? window.prompt(text + "\n\nType " + word + " to confirm.") === word : window.confirm(text);
      if (yes) {
        if (field) field.value = word;
        form.dataset.confirmed = "1";
        form.submit();
      }
      return;
    }
    var d = buildDialog(), p = d.parts;
    pending = { form: form, submitter: submitter, word: word, field: field };
    p.title.textContent = form.dataset.confirmTitle || "Are you sure?";
    p.msg.textContent = text;
    p.ok.textContent = buttonText;
    p.ok.className = "btn " + (form.hasAttribute("data-confirm-safe") ? "" : "danger");
    p.label.hidden = !word;
    p.input.value = "";
    p.said.textContent = "";
    if (word) {
      p.said.append("Type ", el("code", {}, word), " to confirm");
      p.ok.disabled = true;
    } else {
      p.ok.disabled = false;
    }
    d.returnValue = "";
    d.showModal();
    (word ? p.input : p.cancel).focus();
  }
  document.addEventListener("submit", function (e) {
    var form = e.target;
    if (form.method === "dialog") return;
    if (form.dataset.confirmed) { delete form.dataset.confirmed; return; }
    var text = form.dataset.confirm;
    // Saving an environment variable that already exists replaces it.
    var keys = form.dataset.envKeys;
    if (!text && keys !== undefined) {
      var key = (form.elements.key && form.elements.key.value || "").trim();
      if (keys.split(" ").indexOf(key) >= 0) {
        text = key + " already has a value. Saving replaces it and restarts the app; the old value can't be recovered.";
        form.dataset.confirmTitle = "Replace " + key + "?";
        form.dataset.confirmButton = "Replace and restart";
      }
    }
    if (!text) return;
    e.preventDefault();
    ask(form, e.submitter, text);
  });
  // The header's menu on small screens (app.css folds #topmenu below 900 px).
  function menu() {
    var toggle = document.querySelector(".menu-toggle"), panel = document.getElementById("topmenu");
    if (!toggle || !panel) return;
    function set(open) {
      toggle.setAttribute("aria-expanded", open ? "true" : "false");
      if (open) panel.setAttribute("data-open", ""); else panel.removeAttribute("data-open");
    }
    toggle.addEventListener("click", function () { set(!panel.hasAttribute("data-open")); });
    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && panel.hasAttribute("data-open")) { set(false); toggle.focus(); }
    });
    document.addEventListener("click", function (e) {
      if (panel.hasAttribute("data-open") && !e.target.closest(".topbar")) set(false);
    });
    var wide = window.matchMedia("(min-width: 901px)");
    var reset = function () { if (wide.matches) set(false); };
    if (wide.addEventListener) wide.addEventListener("change", reset);
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", menu); else menu();

  // A form posts once: a second click while the page loads would run the
  // action twice (two builds, two tokens). Registered after the confirm
  // handler, so a form waiting for its dialog isn't marked. The button isn't
  // disabled (a disabled submitter drops its name and value from the form).
  document.addEventListener("submit", function (e) {
    var form = e.target;
    if (e.defaultPrevented || form.method !== "post" || form.hasAttribute("hx-post")) return;
    if (form.dataset.submitting) { e.preventDefault(); return; }
    form.dataset.submitting = "1";
    form.setAttribute("aria-busy", "true");
  });
  // Back to a page from the history cache: its forms can post again.
  window.addEventListener("pageshow", function (e) {
    if (!e.persisted) return;
    document.querySelectorAll("form[data-submitting]").forEach(function (f) {
      delete f.dataset.submitting;
      f.removeAttribute("aria-busy");
    });
  });
  // With JS, the typed confirmation happens in the dialog: hide the inline
  // field (its value is filled in when the dialog is confirmed).
  function moveConfirmFields(root) {
    root.querySelectorAll("form[data-confirm-type] [data-confirm-input]").forEach(function (input) {
      if (!window.HTMLDialogElement) return;
      var wrap = input.closest("label") || input;
      input.removeAttribute("required");
      input.type = "hidden";
      if (wrap !== input) {
        wrap.parentNode.insertBefore(input, wrap);
        wrap.hidden = true;
      }
    });
  }

  // Times: <time datetime data-local> is written in UTC by the server and
  // shown in the reader's own time zone (UTC stays in the tooltip).
  function localTimes(root) {
    if (!window.Intl) return;
    root.querySelectorAll("time[data-local]").forEach(function (t) {
      if (t.dataset.done) return;
      var d = new Date(t.getAttribute("datetime"));
      if (isNaN(d)) return;
      t.dataset.done = "1";
      t.title = t.textContent;
      var opts = t.dataset.local === "date" ? { dateStyle: "medium" } : { dateStyle: "medium", timeStyle: "short" };
      t.textContent = d.toLocaleString(undefined, opts);
    });
  }
  // The admins' maintenance form takes UTC: show the local time next to it.
  function utcHints(root) {
    root.querySelectorAll("input[data-utc]").forEach(function (input) {
      var hint = input.parentNode.querySelector("[data-utc-hint]");
      if (!hint) return;
      var show = function () {
        var d = input.value ? new Date(input.value + ":00Z") : null;
        hint.textContent = d && !isNaN(d) ? "= " + d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" }) + " your time" : "";
      };
      input.addEventListener("input", show);
      show();
    });
  }

  // data-show-when="field=value": a field that only matters for one choice
  // of its form's select (the domain of a domain grant). Always shown
  // without JavaScript.
  function showWhen(root) {
    root.querySelectorAll("[data-show-when]").forEach(function (box) {
      var rule = box.dataset.showWhen.split("="), form = box.closest("form");
      var source = form && form.elements[rule[0]];
      if (!source) return;
      var apply = function () {
        box.hidden = source.value !== rule[1];
        box.querySelectorAll("input, select").forEach(function (f) { f.disabled = box.hidden; f.required = !box.hidden; });
      };
      source.addEventListener("change", apply);
      apply();
    });
  }

  function decorate(root) {
    showWhen(root);
    moveConfirmFields(root);
    localTimes(root);
    utcHints(root);
  }
  document.addEventListener("htmx:after:process", function (e) { localTimes(e.target); });

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", function () { init(document.body); decorate(document); });
  } else {
    init(document.body);
    decorate(document);
  }
})();
