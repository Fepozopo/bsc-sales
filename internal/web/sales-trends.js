const form = document.querySelector("#sales-trends-filters");
const comparison = form.elements.namedItem("compare");
const year = form.elements.namedItem("year");
const error = document.querySelector("#trends-year-error");

/** Updates the inline error and returns whether the two years are distinct. */
function validateYears() {
  // The required dropdowns handle empty selections through native validation.
  const duplicate = year.value !== "" && year.value === comparison.value;
  error.textContent = duplicate ? "Choose two different years." : "";
  comparison.setAttribute("aria-invalid", String(duplicate));
  year.setAttribute("aria-invalid", String(duplicate));
  return !duplicate;
}

comparison.addEventListener("change", validateYears);
year.addEventListener("change", validateYears);
form.addEventListener("submit", (event) => {
  if (!validateYears()) {
    event.preventDefault();
    year.focus();
  }
});
