// One box selects all rules, and the summary is about those selected.
"use strict";
(() => {
  const label = document.getElementById("all"), all = label.querySelector("input");
  const boxes = Array.from(document.querySelectorAll('input[form="selected"]'));
  const summary = document.getElementById("impact"), ofAll = summary.textContent;
  let soon, asked;

  async function count(ids) {
    asked?.abort();
    asked = new AbortController();
    const { signal } = asked;
    let text = "";
    try {
      const r = await fetch("rules/impact?" + new URLSearchParams(ids.map((id) => ["id", id])), { signal });
      // Something else comes after signing out, for example.
      if (r.ok && r.headers.get("Content-Type").startsWith("text/plain")) text = await r.text();
    } catch { /* no answer */ }
    if (!signal.aborted) summary.textContent = text || "The selected rules could not be counted. Reload the page.";
  }

  const show = () => {
    const ids = boxes.filter((b) => b.checked).map((b) => b.value);
    all.checked = ids.length === boxes.length;
    all.indeterminate = ids.length > 0 && !all.checked;
    clearTimeout(soon);
    if (ids.length) {
      soon = setTimeout(count, 150, ids);
    } else {
      asked?.abort();
      summary.textContent = ofAll;
    }
  };
  label.hidden = false;
  all.addEventListener("change", () => { boxes.forEach((b) => { b.checked = all.checked; }); show(); });
  boxes.forEach((b) => b.addEventListener("change", show));
  addEventListener("pageshow", show); // the browser may have kept some
})();
