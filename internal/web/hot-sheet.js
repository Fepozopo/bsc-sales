/** Reports generation and starts the Excel download on the Hot Sheet page. */
const form = document.querySelector("#hot-sheet-download");
const productLine = form.elements.namedItem("product_line");
const button = form.querySelector('button[type="submit"]');
const downloadStatus = document.querySelector("#hot-sheet-status");
const objectURLLifetime = 60_000;

/** Handles a valid submit event, keeping one workbook request in flight on this page. */
async function downloadHotSheet(event) {
  event.preventDefault();
  if (button.disabled) {
    return;
  }

  const url = new URL(form.action);
  url.searchParams.set(productLine.name, productLine.value);
  button.disabled = true;
  productLine.disabled = true;
  downloadStatus.classList.remove("form-error");
  downloadStatus.textContent = "Generating Hot Sheet…";

  try {
    const response = await fetch(url);
    if (response.redirected) {
      downloadStatus.classList.add("form-error");
      downloadStatus.textContent = "Your session may have expired. Reload this page to sign in again.";
      return;
    }
    // A full or timed-out server queue is temporary; let the user retry.
    if (response.status === 503) {
      downloadStatus.classList.add("form-error");
      downloadStatus.textContent = "Hot Sheet downloads are busy. Please try again in a few seconds.";
      return;
    }

    // The export endpoint supplies an ASCII Excel filename. Require an
    // attachment so an HTML error page cannot be saved as a workbook.
    const disposition = response.headers.get("Content-Disposition") ?? "";
    const filename = /^attachment;\s*filename="?([\w.-]+\.xlsx)"?$/i.exec(disposition)?.[1];
    if (!response.ok || !filename) {
      throw new Error("Expected a Hot Sheet workbook");
    }

    const objectURL = URL.createObjectURL(await response.blob());
    const link = document.createElement("a");
    link.href = objectURL;
    link.download = filename;
    // Give the browser time to read the blob before releasing it.
    setTimeout(() => URL.revokeObjectURL(objectURL), objectURLLifetime);
    link.click();
    downloadStatus.textContent = "Hot Sheet download started.";
  } catch {
    downloadStatus.classList.add("form-error");
    downloadStatus.textContent = "Couldn’t download the Hot Sheet. Please try again.";
  } finally {
    button.disabled = false;
    productLine.disabled = false;
  }
}

form.addEventListener("submit", downloadHotSheet);
