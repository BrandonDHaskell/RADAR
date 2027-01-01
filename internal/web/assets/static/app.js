"use strict";

const reason = document.getElementById("reason");
const list = document.getElementById("list");
const detail = document.getElementById("detail");

// Filters apply as soon as one changes.
document.getElementById("filters").addEventListener("change", (e) => {
  if (e.target.matches("select")) e.currentTarget.requestSubmit();
});

// Keep the list where it was after each page load.
const scrollKey = "radar-list-scroll";
list.scrollTop = Number(sessionStorage.getItem(scrollKey)) || 0;
list.querySelector(".row[aria-current]")?.scrollIntoView({ block: "nearest" });
addEventListener("pagehide", () => sessionStorage.setItem(scrollKey, list.scrollTop));

// Focus the details so that the arrow and page keys scroll them.
detail.focus({ preventScroll: true });

// A reason is saved when the cursor leaves the box, or along with whichever
// button is pressed next.
if (reason) {
  const status = document.getElementById("reason-status");
  let saved = reason.value;

  const save = async () => {
    if (reason.value === saved) return;
    const form = document.getElementById("reason-form");
    const value = reason.value;
    try {
      const response = await fetch(form.action, {
        method: "POST",
        body: new URLSearchParams(new FormData(form)),
        redirect: "manual", // success is a redirect there is no need to follow
        keepalive: true,
      });
      if (response.type !== "opaqueredirect") throw new Error(response.statusText);
      saved = value;
      status.textContent = "Reason saved.";
    } catch {
      status.textContent = "Your reason wasn't saved. Check that radar web is still running, then edit it again.";
    }
  };
  reason.addEventListener("change", save);

  document.addEventListener("submit", (e) => {
    if (e.target.method !== "post" || e.target.contains(reason) || e.target.closest(".toast")) return;
    if (reason.value === saved) return;
    const field = document.createElement("input");
    field.type = "hidden";
    field.name = "reason";
    field.value = reason.value;
    e.target.append(field);
  });
}

document.addEventListener("keydown", (e) => {
  const apply = document.getElementById("apply");
  if (e.key === "Escape") {
    if (apply?.open) {
      apply.open = false;
      apply.querySelector("summary").focus();
    } else if (e.target === reason) {
      reason.blur();
      detail.focus({ preventScroll: true });
    }
    return;
  }
  if (e.ctrlKey || e.metaKey || e.altKey || e.repeat || e.target.matches("input, select, textarea")) return;
  const control = document.querySelector(`[data-key="${CSS.escape(e.key.toLowerCase())}"]`);
  if (!control) return;
  e.preventDefault();
  control.click();
  if (control.matches("summary") && apply.open) apply.querySelector("input[type=date]").focus();
});
