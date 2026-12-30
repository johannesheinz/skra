// Keeps the import summary in step with the per-row "exclude" checkboxes: an
// excluded duplicate is imported as new, so it moves from the duplicate count
// to the new count without changing the total.
(function () {
  function update() {
    const summary = document.querySelector(".import-summary");
    if (!summary) return;
    const checked = document.querySelectorAll('input[name="exclude"]:checked').length;
    const baseNew = Number(summary.dataset["new"] || 0);
    const baseDuplicate = Number(summary.dataset.duplicate || 0);
    const newCount = baseNew + checked;
    const duplicateCount = Math.max(0, baseDuplicate - checked);

    const newEl = summary.querySelector("[data-summary-new]");
    const duplicateEl = summary.querySelector("[data-summary-duplicate]");
    const wordEl = summary.querySelector("[data-summary-dup-word]");
    if (newEl) newEl.textContent = String(newCount);
    if (duplicateEl) duplicateEl.textContent = String(duplicateCount);
    if (wordEl) {
      wordEl.textContent =
        duplicateCount === 1 ? summary.dataset.dupSingular : summary.dataset.dupPlural;
    }

    document.querySelectorAll('input[name="exclude"]').forEach(function (box) {
      const row = box.closest("tr");
      if (row) row.classList.toggle("excluded", box.checked);
    });
  }

  document.addEventListener("change", function (event) {
    if (event.target && event.target.matches('input[name="exclude"]')) update();
  });
  // htmx replaces the results/footer when the match keys change; the fresh
  // fragment has no exclusions, so this resets the summary too.
  document.body.addEventListener("htmx:after:swap", update);
  document.addEventListener("DOMContentLoaded", update);
})();
