// One press signs a judge in: the account is read-only and its password is on the page.
const look = document.getElementById("look"), oops = document.getElementById("oops");
look?.addEventListener("click", async () => {
  look.disabled = true; oops.hidden = true;
  try {
    const r = await fetch("/dashboard/api/login", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ email: look.dataset.user, password: look.dataset.pass }) });
    if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || "Signing in failed. Try again.");
    location.href = "/dashboard/";
  } catch (err) { oops.textContent = err.message; oops.hidden = false; }
  look.disabled = false;
});
