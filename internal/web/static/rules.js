// One box selects all rules, another finds some of them, and the summary is
// about those selected, or else about those shown.
"use strict";
(() => {
  const label = document.getElementById("all"), all = label.querySelector("input");
  const boxes = Array.from(document.querySelectorAll('input[form="selected"]'));
  const summary = document.getElementById("impact"), ofAll = summary.textContent;
  const find = document.querySelector("#find input"), key = "find " + location.pathname;
  let soon, asked;

  // What can be found of a rule: its name, conditions and tags, as they look.
  const plain = (s) => s.toLowerCase().replaceAll("\u2212", "-");
  const rows = new Map(boxes.map((b) => {
    const li = b.closest("li");
    return [b, { li, text: plain(Array.from(li.querySelectorAll("h2, .terms > li, .effect"), (e) => e.textContent).join("\n")) }];
  }));
  const shown = () => boxes.filter((b) => !rows.get(b).li.hidden);

  // A box for each group does the same for the rules in it.
  const groups = Array.from(document.querySelectorAll(".group"), (li) => ({
    li, box: li.querySelector(".together input"), combine: li.querySelector(".together a"),
    boxes: boxes.filter((b) => li.contains(b)),
  }));
  const reflect = (box, of) => {
    const seen = of.filter((b) => !rows.get(b).li.hidden);
    box.checked = seen.length > 0 && seen.every((b) => b.checked);
    box.indeterminate = !box.checked && of.some((b) => b.checked);
  };
  const choose = (box, of) => {
    of.forEach((b) => { if (!rows.get(b).li.hidden) b.checked = box.checked; });
    show();
  };

  async function count(ids, found) {
    asked?.abort();
    asked = new AbortController();
    const { signal } = asked;
    let text = "";
    try {
      const v = new URLSearchParams(ids.map((id) => ["id", id]));
      if (found) v.set("shown", "1");
      const r = await fetch("rules/impact?" + v, { signal });
      // Something else comes after signing out, for example.
      if (r.ok && r.headers.get("Content-Type").startsWith("text/plain")) text = await r.text();
    } catch { /* no answer */ }
    if (!signal.aborted) summary.textContent = text || "The rules could not be counted. Reload the page.";
  }

  const show = () => {
    const visible = shown(), selected = boxes.filter((b) => b.checked), some = visible.length < boxes.length;
    reflect(all, boxes);
    groups.forEach((g) => reflect(g.box, g.boxes));
    clearTimeout(soon);
    const about = selected.length || !some ? selected : visible;
    if (about.length) {
      soon = setTimeout(count, 150, about.map((b) => b.value), !selected.length);
    } else {
      asked?.abort();
      summary.textContent = some ? "" : ofAll;
    }
  };

  // A selected rule stays in sight, so that nothing is done to one unseen.
  const filter = () => {
    const words = plain(find.value).split(/\s+/).filter(Boolean);
    for (const [b, { li, text }] of rows) li.hidden = !b.checked && !words.every((w) => text.includes(w));
    for (const g of groups) {
      const seen = g.boxes.filter((b) => !rows.get(b).li.hidden).length;
      g.li.hidden = !seen;
      if (g.combine) g.combine.hidden = seen < g.boxes.length; // it is about all of them
    }
    document.getElementById("none").hidden = shown().length > 0;
    show();
  };

  label.hidden = document.getElementById("find").hidden = false;
  find.addEventListener("input", () => { sessionStorage.setItem(key, find.value); filter(); });
  all.addEventListener("change", () => choose(all, boxes));
  groups.forEach((g) => { g.box.hidden = false; g.box.addEventListener("change", () => choose(g.box, g.boxes)); });
  boxes.forEach((b) => b.addEventListener("change", show));
  // The browser may have kept what was selected. Every action loads the page
  // again, which should not end the search.
  addEventListener("pageshow", () => { find.value = sessionStorage.getItem(key) ?? ""; filter(); });
})();
