// The word before a condition switches it between "and" and "not". Where that
// is a link the server does it.
"use strict";
document.addEventListener("click", (e) => {
  const b = e.target.closest("button.toggle");
  if (!b) return;
  const row = b.parentElement, input = row.querySelector("input"), not = input.name === "q";
  input.name = not ? "x" : "q";
  row.classList.toggle("not", not);
  b.textContent = not ? "not" : b.dataset.and;
});
