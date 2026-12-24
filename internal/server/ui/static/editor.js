// The code editor. It colours a <textarea data-code="NAME">, numbers its lines
// and helps with indentation. The text field stays the one that is typed into
// and sent, so forms, undo and spell checkers work as usual, and without this
// script it is a plain text field. NAME is a file name, or "#id" of the field
// that contains one.
(() => {
  "use strict";

  // Colours. The class names are those of chroma, which colours code.css.

  const words = (list) => new Set(list.split(" "));
  const nixKeywords = words("let in with inherit if then else assert rec or");
  const nixConstants = words("true false null");
  const nixBuiltins = words("abort baseNameOf builtins derivation dirOf fetchGit fetchTarball fetchurl import isNull map removeAttrs throw toString");

  const assigned = /(?:\.(?:[\w'-]+|"[^"\n]*"))*\s*=(?!=)/y;

  // Nix needs more than patterns: strings contain code, which contains strings.
  const nix = (text) => {
    const out = [];
    let at = 0;
    const take = (kind, end) => {
      const last = out[out.length - 1];
      if (last?.[0] === kind) last[1] += text.slice(at, end);
      else if (end > at) out.push([kind, text.slice(at, end)]);
      at = end;
    };
    const match = (pattern) => {
      pattern.lastIndex = at;
      return pattern.exec(text)?.[0].length ?? 0;
    };
    // Every open string or ${ } is an entry: the closing quote, or how many
    // braces are open.
    const open = [0];
    while (at < text.length) {
      const top = open.length - 1;
      const quote = open[top];
      let n;
      if (typeof quote === "string") {
        if (text.startsWith("${", at)) {
          take("si", at + 2);
          open.push(0);
        } else if (quote === "''" && (n = match(/'''|''\$|''\\[^]|\$\$/y))) take("se", at + n);
        else if (quote === '"' && (n = match(/\\[^]|\$\$/y))) take("se", at + n);
        else if (text.startsWith(quote, at)) {
          take("s", at + quote.length);
          open.pop();
        } else take("s", at + (quote === '"' ? match(/[^"\\$]+|\$/y) : match(/(?:[^'$]|'(?!'))+|\$/y)));
        continue;
      }
      if ((n = match(/\s+/y))) take("", at + n);
      else if ((n = match(/#.*/y))) take("c1", at + n);
      else if ((n = match(/\/\*[^]*?(?:\*\/|$(?![^]))/y))) take("cm", at + n);
      else if ((n = match(/"|''/y))) {
        open.push(text.slice(at, at + n));
        take("s", at + n);
      } else if ((n = match(/(?:\.\.?|~)(?:\/[\w.+-]+)+|\/[\w.+-]+(?:\/[\w.+-]+)*|<[\w.+-]+(?:\/[\w.+-]+)*>/y))) take("s", at + n);
      else if ((n = match(/\d+(?:\.\d*)?(?:[eE][+-]?\d+)?/y))) take("m", at + n);
      else if ((n = match(/[A-Za-z_][\w'-]*/y))) {
        const word = text.slice(at, at + n);
        const after = text[at - 1] === ".";
        const kind = after ? "" : nixKeywords.has(word) ? "k" : nixConstants.has(word) ? "kc" : nixBuiltins.has(word) ? "nb" : "";
        assigned.lastIndex = at + n;
        take(kind || (assigned.test(text) ? "nv" : ""), at + n);
      } else if (text[at] === "}" && quote === 0 && top > 0) {
        take("si", at + 1);
        open.pop();
      } else {
        if (text[at] === "$" && text[at + 1] === "{") {
          take("si", at + 2);
          open.push(0);
          continue;
        }
        if (text[at] === "{") open[top]++;
        if (text[at] === "}") open[top] = Math.max(0, quote - 1);
        take("{}[]();:".includes(text[at]) ? "" : "o", at + 1);
      }
    }
    return out;
  };

  // The other languages are lists of patterns. The first that fits wins.
  const patterns = (...rules) => (text) => {
    const out = [];
    let plain = "";
    let at = 0;
    next: while (at < text.length) {
      for (const [kind, pattern] of rules) {
        pattern.lastIndex = at;
        const found = pattern.exec(text)?.[0];
        if (!found) continue;
        if (plain) out.push(["", plain]);
        plain = "";
        out.push([kind, found]);
        at += found.length;
        continue next;
      }
      plain += text[at++];
    }
    if (plain) out.push(["", plain]);
    return out;
  };
  const strings = [["s", /"(?:[^"\\\n]|\\[^])*"?|'(?:[^'\\\n]|\\[^])*'?/y]];
  const rest = [["kc", /\b(?:true|false|null|none|None|True|False|nil)\b/y], ["m", /\b\d[\w.]*/y], ["", /[\w$-]+/y]];
  const keywords = ["k", /\b(?:and|as|async|await|break|case|class|const|continue|def|default|do|elif|else|enum|export|extends|fn|for|from|func|function|if|impl|import|in|interface|let|local|match|mut|new|not|or|package|pass|pub|return|static|struct|switch|then|type|use|var|while|with|yield)\b/y];

  const json = patterns(["nt", /"(?:[^"\\\n]|\\.)*"(?=\s*:)/y], ["s", /"(?:[^"\\\n]|\\.)*"?/y], ["kc", /\b(?:true|false|null)\b/y], ["m", /-?\b\d[\d.eE+-]*/y]);
  const shell = patterns(
    ["c1", /(?:^|(?<=[\s;(]))#.*/my],
    ["s", /'[^']*'?/y],
    ["s", /"(?:[^"\\]|\\[^])*"?/y],
    ["nv", /\$(?:\{[^}\n]*\}?|\w+|[@*#?$!-])/y],
    ["nv", /(?:^|(?<=[\s;(]))[A-Za-z_]\w*(?==)/my],
    ["k", /(?<![\w./-])(?:if|then|elif|else|fi|for|while|until|do|done|case|esac|in|function|return|local|export|set)(?![\w./-])/y],
    ["nb", /(?<![\w./-])(?:cd|echo|printf|read|exit|exec|eval|source|trap|test|unset|shift|alias)(?![\w./-])/y],
    ["", /[\w./-]+/y],
  );
  const markdown = patterns(
    ["s", /^```[^]*?(?:^```.*$|$(?![^]))/my],
    ["gh", /^#{1,6} .*/my],
    ["k", /^\s*(?:[-*+]|\d+\.) /my],
    ["s", /`[^`\n]+`/y],
    ["gs", /\*\*[^*\n]+\*\*/y],
    ["nt", /!?\[[^\]\n]*\]\([^)\n]*\)/y],
    ["", /\w+/y],
  );
  const markup = patterns(["cm", /<!--[^]*?(?:-->|$(?![^]))/y], ["nt", /<\/?[\w:-]+|\/?>/y], ["s", /"[^"\n]*"/y]);
  const hash = patterns(["c1", /(?:^|(?<=\s))#.*/my], ...strings, ["nt", /^\s*\[.*\]\s*$/my], ["nv", /^[ \t]*(?:- )?[\w."-]+(?=\s*[=:])/my], ...rest);
  const script = patterns(["c1", /#.*/y], ...strings, keywords, ...rest);
  const braces = patterns(["c1", /\/\/.*/y], ["cm", /\/\*[^]*?(?:\*\/|$(?![^]))/y], ["s", /`(?:[^`\\]|\\[^])*`?/y], ...strings, keywords, ...rest);
  const dashes = patterns(["c1", /--.*/y], ...strings, keywords, ...rest);
  const plain = (text) => [["", text]];

  const languages = [
    [/\.nix$/, nix, "#"],
    [/\.json$|(^|\/)flake\.lock$/, json, ""],
    [/\.(?:sh|bash|zsh|fish)$|(^|\/)(?:\.envrc|\.?(?:bash|zsh)rc|\.?(?:bash_|z)?profile)$/, shell, "#"],
    [/\.(?:md|markdown)$/, markdown, ""],
    [/\.(?:html?|xml|svg)$/, markup, ""],
    [/\.(?:py|rb|pl|r)$/, script, "#"],
    [/\.(?:js|mjs|ts|tsx|jsx|go|rs|c|h|cpp|hpp|java|kt|css|scss|jsonc|kdl|zig|swift|php)$/, braces, "//"],
    [/\.(?:lua|sql|hs)$/, dashes, "--"],
    [/\.txt$|(^|\/)motd$/, plain, ""],
    [/(?:)/, hash, "#"],
  ];

  const nameOf = (area) => {
    const name = area.dataset.code;
    return (name.startsWith("#") ? (document.getElementById(name.slice(1))?.value ?? "") : name).trim();
  };
  const language = (area) => languages.find(([pattern]) => pattern.test(nameOf(area)));

  // Drawing.

  const editors = new WeakMap();
  const limit = 50_000; // longer texts are not coloured, so that typing stays fast

  const make = (tag, name) => {
    const e = document.createElement(tag);
    e.className = name;
    e.setAttribute("aria-hidden", "true");
    const inner = e.appendChild(document.createElement("div"));
    return [e, inner];
  };

  const setup = (area) => {
    if (editors.has(area)) return;
    const focused = document.activeElement === area;
    const box = document.createElement("div");
    box.className = "editor";
    const [numbers, count] = make("div", "editor-numbers");
    const [view, code] = make("pre", "editor-view chroma");
    area.before(box);
    box.append(numbers, view, area);
    area.wrap = "off";
    if (!area.readOnly) area.title ||= "Tab indents. Press Esc and then Tab to leave the field.";

    let lines = 0;
    let shown = null;
    let coloured = null;
    const scroll = () => {
      code.style.transform = `translate(${-area.scrollLeft}px, ${-area.scrollTop}px)`;
      count.style.transform = `translateY(${-area.scrollTop}px)`;
    };
    const draw = () => {
      const text = area.value;
      const colour = text.length > limit ? plain : language(area)[1];
      if (text === shown && colour === coloured) return;
      shown = text;
      coloured = colour;
      const parts = document.createDocumentFragment();
      for (const [kind, part] of colour(text)) {
        if (!kind) {
          parts.append(part);
          continue;
        }
        const span = document.createElement("span");
        span.className = kind;
        span.textContent = part;
        parts.append(span);
      }
      code.replaceChildren(parts);
      const now = text.split("\n").length;
      if (now !== lines) {
        lines = now;
        count.textContent = Array.from({ length: now }, (_, i) => i + 1).join("\n");
        numbers.style.width = `calc(${String(now).length}ch + 24px)`;
      }
      scroll();
    };
    area.addEventListener("scroll", scroll, { passive: true });
    area.addEventListener("input", draw);
    editors.set(area, draw);
    draw();
    if (focused) area.focus();
  };

  const setupAll = (root) => {
    if (root.matches?.("textarea[data-code]")) setup(root);
    for (const area of root.querySelectorAll("textarea[data-code]")) setup(area);
  };
  document.addEventListener("DOMContentLoaded", () => setupAll(document));
  document.addEventListener("htmx:load", (event) => setupAll(event.target));
  // Another file name can mean another language.
  document.addEventListener("input", (event) => {
    if (!event.target.id) return;
    for (const area of document.querySelectorAll(`textarea[data-code="#${CSS.escape(event.target.id)}"]`)) editors.get(area)?.();
  });
  document.addEventListener("reset", (event) => {
    setTimeout(() => {
      for (const area of event.target.querySelectorAll("textarea[data-code]")) editors.get(area)?.();
    });
  });

  // Keys.

  // Replaces a part of the text in a way that undo knows about.
  const replace = (area, from, to, text) => {
    area.setSelectionRange(from, to);
    if (from === to && !text) return;
    if (document.execCommand(text ? "insertText" : "delete", false, text)) return;
    area.setRangeText(text, from, to, "end");
    area.dispatchEvent(new Event("input", { bubbles: true }));
  };
  // Browsers follow the cursor while somebody types, but not after a script.
  const follow = (area) => {
    const height = parseFloat(getComputedStyle(area).lineHeight);
    const top = area.value.slice(0, area.selectionStart).split("\n").length * height;
    if (top - height < area.scrollTop) area.scrollTop = top - height;
    else if (top + height > area.scrollTop + area.clientHeight) area.scrollTop = top + height - area.clientHeight;
    area.scrollLeft = 0;
  };
  const indentOf = (area) => {
    const found = /^(\t| {2,})\S/m.exec(area.value)?.[1];
    if (found === "\t" || (!found && /(^|\/)Makefile$|\.(?:go|mk)$/.test(nameOf(area)))) return "\t";
    return found?.length === 4 ? "    " : "  ";
  };
  // Changes every line that the selection touches and keeps it selected.
  const eachLine = (area, change) => {
    const { selectionStart: start, selectionEnd: end, value } = area;
    const from = value.lastIndexOf("\n", start - 1) + 1;
    // A line of which only the start is selected does not count.
    const last = end > start && value[end - 1] === "\n" ? end - 1 : end;
    const next = value.indexOf("\n", last);
    const to = next < 0 ? value.length : next;
    const before = value.slice(from, to);
    const lines = before.split("\n");
    const after = change(lines).join("\n");
    if (after === before) return;
    replace(area, from, to, after);
    if (start === end) {
      const at = Math.max(from, start + after.length - before.length);
      area.setSelectionRange(at, at);
    } else area.setSelectionRange(from, from + after.length);
  };

  const indent = (area) => {
    const unit = indentOf(area);
    const { selectionStart: start, selectionEnd: end, value } = area;
    if (value.slice(start, end).includes("\n")) {
      eachLine(area, (lines) => lines.map((line) => (line ? unit + line : line)));
      return;
    }
    const column = start - (value.lastIndexOf("\n", start - 1) + 1);
    replace(area, start, end, unit === "\t" ? unit : " ".repeat(unit.length - (column % unit.length)));
  };
  const outdent = (area) => {
    const unit = indentOf(area);
    eachLine(area, (lines) => lines.map((line) => line.replace(unit === "\t" ? /^(?:\t| {1,2})/ : new RegExp(`^(?:\t| {1,${unit.length}})`), "")));
  };
  const comment = (area) => {
    const mark = language(area)[2];
    if (!mark) return;
    eachLine(area, (lines) => {
      const full = lines.filter((line) => line.trim());
      if (!full.length) return lines;
      if (full.every((line) => line.trimStart().startsWith(mark)))
        return lines.map((line) => {
          const at = line.length - line.trimStart().length;
          return line.trim() ? line.slice(0, at) + line.slice(at + mark.length).replace(/^ /, "") : line;
        });
      const column = Math.min(...full.map((line) => line.length - line.trimStart().length));
      return lines.map((line) => (line.trim() ? `${line.slice(0, column)}${mark} ${line.slice(column)}` : line));
    });
  };
  const closing = { "{": "}", "[": "]", "(": ")" };
  const newline = (area) => {
    const { selectionStart: start, selectionEnd: end, value } = area;
    const line = value.slice(value.lastIndexOf("\n", start - 1) + 1, start);
    const base = /^[ \t]*/.exec(line)[0];
    const last = line.trimEnd().slice(-1);
    if (!closing[last]) return replace(area, start, end, "\n" + base);
    const inner = "\n" + base + indentOf(area);
    if (value[end] !== closing[last]) return replace(area, start, end, inner);
    replace(area, start, end, `${inner}\n${base}`);
    area.setSelectionRange(start + inner.length, start + inner.length);
  };
  // A closing bracket on a line of its own moves back by one step.
  const close = (area, bracket) => {
    const { selectionStart: start, selectionEnd: end, value } = area;
    const from = value.lastIndexOf("\n", start - 1) + 1;
    const line = value.slice(from, start);
    const unit = indentOf(area);
    if (start !== end || line.trim() || !line.endsWith(unit)) return false;
    replace(area, start - unit.length, start, bracket);
    return true;
  };

  document.addEventListener("keydown", (event) => {
    const area = event.target;
    if (!editors.has(area) || event.isComposing) return;
    const ctrl = event.ctrlKey || event.metaKey;
    const key = event.key;
    // Esc gives Tab its usual meaning back, once. Only the next Esc closes the
    // dialog around the field.
    const leaving = area.dataset.leave !== undefined;
    if (key !== "Shift") delete area.dataset.leave;
    if (key === "Escape") {
      if (leaving || area.readOnly) return;
      area.dataset.leave = "";
      event.preventDefault();
      return;
    }
    if (ctrl && !event.altKey && key.toLowerCase() === "s" && area.form) {
      event.preventDefault();
      if (!area.readOnly) area.form.requestSubmit();
      return;
    }
    if (area.readOnly || event.altKey) return;
    if (key === "Tab" && !ctrl && !leaving) {
      event.preventDefault();
      (event.shiftKey ? outdent : indent)(area);
    } else if (ctrl && key === "/") {
      event.preventDefault();
      comment(area);
    } else if (key === "Enter" && !ctrl && !event.shiftKey) {
      event.preventDefault();
      newline(area);
      follow(area);
    } else if (!ctrl && (key === "}" || key === "]" || key === ")") && close(area, key)) event.preventDefault();
  });

  // Work that was not saved is not lost by accident.
  const unsaved = () => [...document.querySelectorAll("form[data-guard] textarea")].some((area) => area.value !== area.defaultValue);
  let sending = false; // a form without htmx leaves the page
  document.addEventListener("submit", (event) => (sending = !event.defaultPrevented));
  addEventListener("beforeunload", (event) => {
    if (unsaved() && !sending) event.preventDefault();
    sending = false;
  });
  document.addEventListener("htmx:beforeRequest", (event) => {
    const { requestConfig, target } = event.detail;
    if (requestConfig.verb === "get" && target === document.body && unsaved() && !confirm("Leave without saving your changes?")) event.preventDefault();
  });
})();
