// The few things that HTML and htmx cannot do on their own.
(() => {
  "use strict";

  const on = (type, selector, run) =>
    document.addEventListener(type, (event) => {
      const target = event.target.closest?.(selector);
      if (target) run(target, event);
    });

  // Copy buttons: the text of the element named by data-copy.
  on("click", "[data-copy]", async (button) => {
    const source = document.getElementById(button.dataset.copy);
    const text = (source.value ?? source.textContent).trim();
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      // Without HTTPS there is no clipboard, so select the text instead.
      const range = document.createRange();
      range.selectNodeContents(source);
      getSelection().removeAllRanges();
      getSelection().addRange(range);
      return;
    }
    button.classList.add("copied");
    setTimeout(() => button.classList.remove("copied"), 1500);
  });

  // Themes. htmx leaves the head of the page alone, so its stylesheets follow
  // #colors, which is new after a login and when somebody picks a theme.
  document.addEventListener("htmx:afterSettle", () => {
    const colors = document.getElementById("colors")?.dataset;
    if (!colors) return;
    for (const when of ["day", "night"]) {
      const sheet = document.getElementById(`theme-${when}`);
      if (sheet.getAttribute("href") !== colors[when]) sheet.setAttribute("href", colors[when]);
    }
    document.querySelector("meta[name=color-scheme]").content = colors.scheme;
  });

  // Dialogs. One that gets its content from the server opens together with it.
  on("click", "[data-open]:not([hx-get])", (button) => document.getElementById(button.dataset.open)?.showModal());
  on("htmx:afterSettle", "dialog:not([open])", (dialog, event) => {
    if (event.detail.requestConfig.elt.dataset.open === dialog.id) dialog.showModal();
  });
  on("click", "[data-close]", (button) => button.closest("dialog, .flash")?.[button.closest("dialog") ? "close" : "remove"]());
  on("mousedown", "dialog", (dialog, event) => {
    if (event.target === dialog) dialog.close();
  });

  // Messages appear above the page, or in the dialog that covers it.
  const messages = (element) => {
    const dialog = element?.closest?.("dialog[open]");
    if (!dialog) return document.getElementById("flash");
    let box = dialog.querySelector(".dialog-problem");
    if (!box) {
      box = document.createElement("div");
      box.className = "dialog-problem";
      dialog.querySelector(".box-head").after(box);
    }
    return box;
  };
  // A form in a dialog closes it when the server accepts the form.
  document.addEventListener("htmx:beforeSwap", (event) => {
    const { xhr, requestConfig } = event.detail;
    if (xhr.getResponseHeader("X-Problem")) event.detail.target = messages(requestConfig.elt);
    else if (requestConfig.verb !== "get") requestConfig.elt.closest("dialog[open]")?.close();
  });

  // htmx adds the new version of a part before it removes the old one. The
  // browser would follow the old one down, and end at the bottom of the page.
  let swaps = 0;
  document.addEventListener("htmx:beforeSwap", (event) => {
    if (event.detail.target.id === "flash") return; // a message must not move the page
    const page = document.documentElement.style;
    const swap = ++swaps;
    page.overflowAnchor = "none";
    // The second frame comes after the page was laid out again.
    requestAnimationFrame(() => requestAnimationFrame(() => swap === swaps && (page.overflowAnchor = "")));
  });

  // Menus close when something else is used.
  document.addEventListener("click", (event) => {
    for (const menu of document.querySelectorAll("details.dropdown[open]"))
      if (!menu.contains(event.target)) menu.removeAttribute("open");
  });

  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape")
      for (const menu of document.querySelectorAll("details.dropdown[open]")) menu.removeAttribute("open");
    if (event.key === "/" && !event.ctrlKey && !event.metaKey && !event.target.closest("input, textarea, select, [contenteditable]")) {
      event.preventDefault();
      document.getElementById("search")?.focus();
    }
    // Ctrl+Enter sends the form of a text field with several lines.
    if (event.key === "Enter" && (event.ctrlKey || event.metaKey) && event.target.form) event.target.form.requestSubmit();
  });

  // Lists of packages: chips with a hidden input each.
  const changed = (element) => element.dispatchEvent(new Event("change", { bubbles: true }));
  on("click", "[data-chip]", (button) => {
    const list = document.getElementById(button.dataset.list);
    const name = button.dataset.chip;
    if (![...list.querySelectorAll("input")].some((input) => input.value === name)) {
      const chip = document.getElementById("chip").content.firstElementChild.cloneNode(true);
      const input = chip.querySelector("input");
      input.name = list.dataset.name;
      input.value = name;
      chip.querySelector("span").textContent = name;
      list.append(chip);
      changed(list);
    }
    const picker = button.closest(".picker");
    picker.querySelector(".results").replaceChildren();
    const search = picker.querySelector("input[type=search]");
    search.value = "";
    search.focus();
  });
  on("click", ".chip button", (button) => {
    const list = button.closest(".chips");
    button.closest(".chip").remove();
    changed(list);
  });
  // Picking a result must not take the focus from the search field. That would
  // redraw the form before the click arrives.
  on("mousedown", ".results button", (button, event) => event.preventDefault());
  // What is typed into a search field is not an answer of the form around it.
  document.addEventListener("change", (event) => {
    if (event.target.matches?.(".picker input[type=search]:not([name])")) event.stopPropagation();
  }, true);
  // The name that the server expects differs from the name in the form.
  document.addEventListener("htmx:configRequest", (event) => {
    const input = event.detail.elt;
    if (input.dataset?.query) event.detail.parameters[input.dataset.query] = input.value;
  });
  // Enter in a search field picks the first result instead of sending the form.
  // When that one was added before, Enter does nothing, so that it never adds
  // something that only sounds similar.
  // When the results are still on their way, it waits for them.
  const searches = ".picker input[type=search]";
  const first = (input) => {
    const result = input.closest(".picker").querySelector(".results")?.firstElementChild;
    (result?.matches("button") ? result : result?.querySelector("button"))?.click();
  };
  on("keydown", searches, (input, event) => {
    if (event.key !== "Enter") return;
    event.preventDefault();
    if (input.dataset.shown === input.value) first(input);
    else if (input.value) input.dataset.pick = "";
  });
  on("input", searches, (input) => delete input.dataset.pick);
  on("htmx:beforeRequest", searches, (input) => (input.dataset.asked = input.value));
  on("htmx:afterSettle", ".picker .results", (results) => {
    const input = results.closest(".picker").querySelector("input[type=search]");
    input.dataset.shown = input.dataset.asked;
    if (input.dataset.pick === undefined || input.dataset.shown !== input.value) return;
    delete input.dataset.pick;
    first(input);
  });
  on("click", "[data-fill]", (button) => {
    const input = document.getElementById(button.dataset.fill);
    input.value = button.dataset.value;
    changed(input);
    button.closest(".results")?.replaceChildren();
  });

  // A result that opens a form empties the search.
  on("htmx:beforeRequest", ".picker .results button", (button) => {
    const picker = button.closest(".picker");
    setTimeout(() => {
      picker.querySelector(".results").replaceChildren();
      picker.querySelector("input[type=search]").value = "";
    });
  });
  on("click", "[data-empty]", (button) => document.getElementById(button.dataset.empty).replaceChildren());

  // Files on this computer go into a text field.
  // The text of a file, or null when it is something else, such as an image.
  const textOf = async (file) => {
    const bytes = new Uint8Array(await file.arrayBuffer());
    if (bytes.includes(0)) return null;
    try {
      return new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
    } catch {
      return null;
    }
  };
  const base64 = (file) =>
    new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(reader.result.slice(reader.result.indexOf(",") + 1));
      reader.onerror = reject;
      reader.readAsDataURL(file);
    });

  on("change", "input[type=file][data-into]", async (input) => {
    const file = input.files[0];
    if (!file) return;
    const text = await textOf(file);
    if (text === null) {
      const note = document.createElement("div");
      note.className = "flash error";
      note.textContent = `${file.name} is not a text file. Add it with Upload instead.`;
      messages(input).replaceChildren(note);
      note.scrollIntoView({ block: "nearest" });
      input.value = "";
      return;
    }
    const fill = (field, value) => {
      field.value = value;
      field.dispatchEvent(new Event("input", { bubbles: true }));
    };
    fill(document.getElementById(input.dataset.into), text);
    const path = document.getElementById(input.dataset.path);
    if (path && !path.value) fill(path, file.name);
  });

  // Several files, such as an existing configuration, become one JSON value.
  on("change", "input[type=file][data-folder]", async (input) => {
    const files = [];
    for (const file of input.files) {
      const path = (file.webkitRelativePath || file.name).replace(/^[^/]*\//, input.webkitdirectory ? "" : "$&");
      if (/(^|\/)(\.git|\.direnv|node_modules|result)(\/|$)/.test(path) || file.size > 8 << 20) continue;
      const content = await textOf(file);
      if (content === null) files.push({ path, content: "", data: await base64(file) });
      else if (file.size <= 1 << 20) files.push({ path, content });
    }
    document.getElementById(input.dataset.folder).value = JSON.stringify(files);
  });

  // While a form is redrawn, keep what is being typed and what is open.
  let typing = null;
  const opened = new Map();
  document.addEventListener("htmx:beforeSwap", () => {
    opened.clear();
    for (const d of document.querySelectorAll("section details[id], details.way")) opened.set(d.id, d.open);
    const e = document.activeElement;
    typing = e?.id && /^(INPUT|TEXTAREA)$/.test(e.tagName) && !/^(checkbox|radio|file)$/.test(e.type) ? { id: e.id, value: e.value } : null;
  });
  document.addEventListener("htmx:afterSwap", () => {
    const e = typing && document.getElementById(typing.id);
    if (e && e.value !== typing.value && e.dataset.keep !== undefined) e.value = typing.value;
    typing = null;
    scrollLogs();
  });
  document.addEventListener("htmx:afterSettle", () => {
    for (const [id, open] of opened) {
      const d = document.getElementById(id);
      if (d?.closest("section")) d.open = open;
      else if (d && open) d.open = true; // the address may have opened another one
    }
  });
  // A message about the last action is out of date once the next one starts.
  document.addEventListener("htmx:beforeRequest", (event) => {
    if (event.detail.requestConfig.verb === "get") return;
    for (const box of document.querySelectorAll("#flash, .dialog-problem")) box.replaceChildren();
  });

  // Logs stay at the end unless somebody scrolled up.
  const scrollLogs = () => {
    for (const log of document.querySelectorAll(".log[data-follow]")) {
      if (log.dataset.away === undefined) log.scrollTop = log.scrollHeight;
    }
  };
  document.addEventListener("scroll", (event) => {
    const log = event.target;
    if (!log.classList?.contains("log")) return;
    if (log.scrollHeight - log.scrollTop - log.clientHeight > 40) log.dataset.away = "";
    else delete log.dataset.away;
  }, true);
  document.addEventListener("DOMContentLoaded", scrollLogs);

  // Steps of a job open while they run and close when they worked, unless
  // somebody opened or closed them.
  on("click", "#job .job-step > summary", (head) => (head.parentElement.dataset.touched = ""));
  const syncSteps = () => {
    for (const step of document.querySelectorAll("#job .job-step")) {
      const status = step.querySelector("summary").dataset.status;
      if (step.dataset.status === undefined || step.dataset.status === status) {
        step.dataset.status = status;
        continue;
      }
      step.dataset.status = status;
      step.querySelector(".log").toggleAttribute("data-follow", status === "running");
      if (step.dataset.touched === undefined) step.open = status === "running" || status === "failed";
    }
  };
  document.addEventListener("DOMContentLoaded", syncSteps);
  document.addEventListener("htmx:afterSettle", () => {
    syncSteps();
    scrollLogs();
  });

  const reveal = (box) => box.scrollIntoView({ block: "center", behavior: "smooth" });
  const offline = (element) => {
    if (document.querySelector("[data-offline]")) return;
    const box = messages(element);
    box.replaceChildren(document.getElementById("offline").content.cloneNode(true));
    reveal(box);
  };
  const online = () => document.querySelector("[data-offline]")?.remove();
  document.addEventListener("htmx:sendError", (event) => offline(event.detail.requestConfig.elt));
  document.addEventListener("htmx:afterOnLoad", (event) => {
    if (event.detail.xhr.getResponseHeader("X-Problem")) reveal(event.detail.target);
  });

  // Requests that wait for news. A browser has only a few connections to a
  // server, so none is kept once nobody looks at the page.
  const later = (ms) => new Promise((done) => setTimeout(done, ms));
  const waiting = (xhr) => xhr && xhr.readyState !== 0 && xhr.readyState !== 4;

  // The page of a job: htmx sends the requests, one after the other.
  let news = null;
  const resume = () => {
    if (!document.hidden && !waiting(news) && document.getElementById("poll")) htmx.trigger("#poll", "again");
  };
  on("htmx:beforeSend", "#poll", (poll, event) => (news = event.detail.xhr));
  on("htmx:beforeCleanupElement", "#poll", () => waiting(news) && news.abort());
  on("htmx:sendError", "#poll", () => setTimeout(resume, 3000));
  on("htmx:beforeSwap", "#poll", (poll, event) => {
    // A web server in front of this one says that it cannot reach it.
    if (event.detail.xhr.status < 500 || event.detail.xhr.getResponseHeader("X-Problem")) return online();
    event.detail.shouldSwap = false;
    offline(poll);
    setTimeout(resume, 3000);
  });

  // Other pages: #live knows what the page shows, and its address answers when
  // that has changed in another window, on the command line or by an agent.
  const live = () => document.getElementById("live");
  let asked = null;
  const own = new Set(); // requests that this page sent on its own behalf
  document.addEventListener("htmx:beforeSend", (event) => own.add(event.detail.xhr));
  const loading = () => {
    for (const xhr of own) if (!waiting(xhr)) own.delete(xhr);
    return own.size > 0;
  };
  // The server has to know whether the page saw the last change.
  document.addEventListener("htmx:configRequest", (event) => {
    if (event.detail.verb !== "get" && live()) event.detail.headers["X-Seen"] = live().dataset.seen ?? "";
  });

  const edited = (field) => {
    if (/^(hidden|search|submit|button)$/.test(field.type) || field.closest("#side")) return false;
    if (/^(checkbox|radio)$/.test(field.type)) return field.checked !== field.defaultChecked;
    if (field.tagName !== "SELECT") return field.value !== field.defaultValue;
    return field.selectedIndex !== Math.max(0, [...field.options].findIndex((option) => option.defaultSelected));
  };
  // Nobody loses a place or something typed when the page is drawn again, nor
  // a secret that is shown only once.
  const idle = () =>
    !loading() && !document.querySelector("dialog[open], details.dropdown[open], #main :focus-visible, #main [data-once]") && getSelection().isCollapsed &&
    ![...document.querySelectorAll("#main input, #main textarea, #main select")].some(edited);

  const redraw = async () => {
    const file = document.querySelector("#side input[name=file]:checked")?.value;
    await htmx.ajax("GET", location.pathname + location.search, { target: "#main", select: "#main", swap: "outerHTML show:none" });
    const tab = [...document.querySelectorAll("#side input[name=file]")].find((input) => input.value === file);
    if (tab && !tab.checked) tab.click();
  };
  const notify = (notice, done) => {
    const old = document.querySelector("#flash [data-notice]");
    old?.remove();
    if (!notice) return;
    const box = notice.content.firstElementChild.cloneNode(true);
    box.dataset.notice = "";
    if (done) box.querySelector("[data-redraw]")?.remove();
    // The page does not show the changes of the last message either.
    else if (old?.querySelector("[data-redraw]")) box.querySelector("ul")?.prepend(...[...old.querySelectorAll("li")].slice(-5));
    document.getElementById("flash").append(box);
  };
  on("click", "[data-redraw]", async (button) => {
    button.closest(".flash").remove();
    await redraw();
  });

  const apply = async (box) => {
    const notice = box.querySelector("template");
    if (box.dataset.changed === "notice") return notify(notice);
    if (notice && !idle()) return notify(notice);
    while (!idle()) {
      await later(1000);
      if (live() !== box) return;
    }
    await redraw();
    notify(notice, true);
  };
  const follow = async () => {
    const box = live();
    if (asked || document.hidden || !box?.dataset.url) return;
    asked = { box, stop: new AbortController() };
    const { signal } = asked.stop;
    let next = null;
    let gone = false;
    try {
      const answer = await fetch(box.dataset.url, { signal });
      gone = answer.redirected; // to the login
      if (answer.ok && !gone) next = new DOMParser().parseFromString(await answer.text(), "text/html").getElementById("live");
    } catch {}
    if (!next && !gone && !signal.aborted) await later(5000);
    // The change may be the one that this page is making.
    while (loading()) await later(100);
    asked = null;
    if (gone) return;
    if (next && live() === box) {
      box.replaceWith(next);
      if (next.dataset.changed) await apply(next);
    }
    follow();
  };
  const moved = () => {
    if (asked && asked.box !== live()) asked.stop.abort();
    follow();
  };
  document.addEventListener("htmx:afterSettle", moved);
  document.addEventListener("DOMContentLoaded", follow);
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      if (waiting(news)) news.abort();
      asked?.stop.abort();
    } else {
      resume();
      follow();
    }
  });
})();
