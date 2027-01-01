"use strict";

const list = document.getElementById("list");
const detail = document.getElementById("detail");
const panel = document.getElementById("form");
const box = document.querySelector("textarea[data-autosave]");

// Filters and the stage apply as soon as one changes.
for (const form of document.querySelectorAll("form[data-autosubmit]")) {
  form.addEventListener("change", (e) => {
    if (e.target.matches("select")) form.requestSubmit();
  });
}

// Keep each screen's list where it was after a page load.
const scrollKey = "radar-list-scroll:" + location.pathname;
list.scrollTop = Number(sessionStorage.getItem(scrollKey)) || 0;
list.querySelector(".row[aria-current]")?.scrollIntoView({ block: "nearest" });
addEventListener("pagehide", () => sessionStorage.setItem(scrollKey, list.scrollTop));

// Focus the details so that the arrow and page keys scroll them, unless the
// page opens on a form to fill in.
if (!document.querySelector("[autofocus]")) detail.focus({ preventScroll: true });

// Choosing a company adds it to the contact's list, leaving the menu free to
// add another.
const addCompany = document.getElementById("add-company");
addCompany?.addEventListener("change", () => {
  const option = addCompany.selectedOptions[0];
  if (!option.value) return;
  const label = document.createElement("label");
  const check = document.createElement("input");
  label.className = "check";
  check.type = "checkbox";
  check.name = "company";
  check.value = option.value;
  check.checked = true;
  label.append(check, option.textContent);
  addCompany.before(label);
  option.remove();
  addCompany.value = "";
});

// The box is saved when the cursor leaves it, or along with whichever button
// is pressed next.
if (box) {
  const status = document.getElementById("autosave-status");
  const what = box.dataset.autosave;
  let saved = box.value;

  const save = async () => {
    if (box.value === saved) return;
    const value = box.value;
    try {
      const response = await fetch(box.form.action, {
        method: "POST",
        body: new URLSearchParams(new FormData(box.form)),
        redirect: "manual", // success is a redirect there is no need to follow
        keepalive: true,
      });
      if (response.type !== "opaqueredirect") throw new Error(response.statusText);
      saved = value;
      status.textContent = "Saved.";
    } catch {
      status.textContent = `${what} could not be saved. Check that radar web is still running, then edit the text again.`;
    }
  };
  box.addEventListener("change", save);

  document.addEventListener("submit", (e) => {
    if (e.target.method !== "post" || e.target.contains(box) || e.target.closest(".toast")) return;
    if (box.value === saved) return;
    const field = document.createElement("input");
    field.type = "hidden";
    field.name = box.name;
    field.value = box.value;
    e.target.append(field);
  });
}

document.addEventListener("keydown", (e) => {
  if (e.key === "Escape") {
    if (panel?.open) {
      panel.open = false;
      panel.querySelector("summary").focus();
    } else if (e.target === box) {
      box.blur();
      detail.focus({ preventScroll: true });
    }
    return;
  }
  if (e.ctrlKey || e.metaKey || e.altKey || e.repeat || e.target.matches("input, select, textarea")) return;
  const control = document.querySelector(`[data-key="${CSS.escape(e.key.toLowerCase())}"]`);
  if (!control) return;
  e.preventDefault();
  control.click();
  if (control.matches("summary") && panel.open) panel.querySelector("input:not([type=hidden]), select").focus();
});
