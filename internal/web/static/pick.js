// Selecting words in a subject offers them as a condition.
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

  const wordPart = /[\p{L}\p{N}\p{M}_]/u;

  // The selected text, grown to whole words, as notmuch matches no parts.
  function words() {
    const s = getSelection();
    if (!s.rangeCount || s.isCollapsed) return "";
    const r = s.getRangeAt(0);
    const at = (n) => (n.nodeType === 1 ? n : n.parentElement).closest(".subject");
    const subject = at(r.startContainer) || at(r.endContainer);
    if (!subject || !subject.firstChild) return "";
    const node = subject.firstChild, text = node.data;
    let from = r.startContainer === node ? r.startOffset : 0;
    let to = r.endContainer === node ? r.endOffset : text.length;
    while (from < to && !wordPart.test(text[from])) from++;
    while (to > from && !wordPart.test(text[to - 1])) to--;
    if (from >= to) return "";
    while (from > 0 && wordPart.test(text[from - 1])) from--;
    while (to < text.length && wordPart.test(text[to])) to++;
    return text.slice(from, to).replace(/\s+/g, " ");
  }

  function link(name, phrase) {
    const here = new URLSearchParams(location.search), p = new URLSearchParams();
    for (const k of ["q", "x"]) for (const v of here.getAll(k)) if (v.trim()) p.append(k, v);
    p.append(name, 'subject:"' + phrase.replaceAll('"', '""') + '"');
    return location.pathname.replace(/[^/]*$/, "messages") + "?" + p;
  }

  document.addEventListener("selectionchange", () => {
    const phrase = words();
    bar.hidden = !phrase;
    if (!phrase) return;
    const short = phrase.length > 60 ? phrase.slice(0, 57) + "…" : phrase;
    only.textContent = "Match “" + short + "”";
    not.textContent = "Leave out";
    only.href = link("q", phrase);
    not.href = link("x", phrase);
  });
})();
