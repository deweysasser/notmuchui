// Selecting words in a subject makes them a condition. With a mouse that is at
// once, in the list of messages. With Ctrl held, by touch and by keyboard, and
// on other pages, a bar offers it.
"use strict";
(() => {
  const bar = document.createElement("div");
  bar.className = "pick";
  bar.hidden = true;
  bar.setAttribute("role", "status");
  const only = document.createElement("a"), not = document.createElement("a");
  only.className = "button";
  not.className = "button quiet";
  bar.append(only, not);
  document.body.append(bar);

  const letter = /[\p{L}\p{N}\p{M}_]/u, digit = /\p{N}/u;

  // What notmuch takes as part of a word: letters and digits, and some signs
  // between them, as in don't, AT&T, 3.5 and C++.
  function inWord(t, i) {
    const c = t[i], is = (what, k) => k >= 0 && k < t.length && what.test(t[k]);
    if (c === undefined) return false;
    if (letter.test(c)) return true;
    if ("'’&·".includes(c)) return is(letter, i - 1) && is(letter, i + 1);
    if (".,;".includes(c)) return is(digit, i - 1) && is(digit, i + 1);
    if ("+#".includes(c)) return i > 0 && inWord(t, i - 1);
    return false;
  }

  // The selected text, grown to whole words. Words over 64 bytes are not in the
  // index, so there the selection stays and is searched for as it is.
  function picked() {
    const s = getSelection();
    if (!s.rangeCount || s.isCollapsed) return null;
    const r = s.getRangeAt(0);
    const at = (n) => (n.nodeType === 1 ? n : n.parentElement).closest(".subject");
    const subject = at(r.startContainer) || at(r.endContainer);
    if (!subject || !subject.firstChild) return null;
    const node = subject.firstChild;
    const units = (n) => Array.from(node.data.slice(0, n)).length;
    const text = Array.from(node.data); // characters, not UTF-16 units
    let from = r.startContainer === node ? units(r.startOffset) : 0;
    let to = r.endContainer === node ? units(r.endOffset) : text.length;
    const raw = text.slice(from, to).join("").trim();
    while (from < to && !inWord(text, from)) from++;
    while (to > from && !inWord(text, to - 1)) to--;
    if (from >= to) return raw ? { text: raw, part: true } : null;
    while (inWord(text, from - 1)) from--;
    while (inWord(text, to)) to++;
    const grown = text.slice(from, to).join("");
    const long = grown.split(/\s+/).some((w) => new TextEncoder().encode(w).length > 60);
    return long ? { text: raw, part: true } : { text: grown.replace(/\s+/g, " "), part: false };
  }

  // The server writes the condition.
  function link(name, p) {
    const here = new URLSearchParams(location.search), to = new URLSearchParams();
    for (const k of ["q", "x"]) for (const v of here.getAll(k)) if (v.trim()) to.append(k, v);
    to.append(name, p.text);
    if (p.part) to.append("part", "1");
    return location.pathname.replace(/[^/]*$/, "messages") + "?" + to;
  }

  document.addEventListener("selectionchange", () => {
    const p = picked();
    bar.hidden = !p;
    if (!p) return;
    const short = Array.from(p.text);
    only.textContent = "Match “" + (short.length > 60 ? short.slice(0, 57).join("") + "…" : p.text) + "”";
    not.textContent = "Leave out";
    only.href = link("pick", p);
    not.href = link("leave", p);
  });

  // After a moment, as a double click can become a triple one.
  let soon;
  document.addEventListener("pointerdown", () => clearTimeout(soon));
  document.addEventListener("pointerup", (e) => {
    clearTimeout(soon);
    if (e.pointerType !== "mouse" || e.button !== 0 || e.ctrlKey || e.metaKey || bar.contains(e.target)) return;
    soon = setTimeout(() => {
      const p = picked(), s = getSelection();
      if (!p) return;
      const inList = [s.anchorNode, s.focusNode].some((n) => (n.nodeType === 1 ? n : n.parentElement).closest(".messages .subject"));
      if (inList) location.assign(link("pick", p));
    }, 350);
  });
})();
