const euros = (cents) => (cents / 100).toLocaleString("en", { style: "currency", currency: "EUR" });

function row(left, note, right) {
  const li = document.createElement("li");
  const name = document.createElement("span");
  name.append(left + " ");
  const small = document.createElement("small");
  small.textContent = note;
  name.append(small);
  const value = document.createElement("span");
  value.textContent = right;
  li.append(name, value);
  return li;
}

const products = await (await fetch("/api/products")).json();
document.querySelector("#products").append(
  ...products.map((p) => row(p.name, `${p.from}, ${p.grams} g`, euros(p.price))),
);

const orders = document.querySelector("#orders");
new EventSource("/api/orders").onmessage = (event) => {
  const order = JSON.parse(event.data);
  orders.querySelector(".empty")?.remove();
  orders.prepend(row(order.order, order.voucher ? `voucher ${order.voucher}` : "", euros(order.amount)));
  while (orders.children.length > 8) orders.lastElementChild.remove();
};

const button = document.querySelector("#fix");
function show(fixed) {
  document.querySelector("#bug-title").textContent = fixed ? "Payments with a voucher work" : "Payments with a voucher fail";
  document.querySelector("#bug-text").textContent = fixed
    ? "The shop understands the new format. Send a failed request again from the console to see the difference."
    : "The payment service changed its format, and the shop answers with status 500. Ship the fix, then send a failed request again from the console.";
  button.textContent = fixed ? "Bring the bug back" : "Ship the fix";
  button.dataset.fixed = fixed;
}
show((await (await fetch("/api/fix")).json()).fixed);
button.addEventListener("click", async () => {
  const answer = await fetch("/api/fix", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ fixed: button.dataset.fixed !== "true" }),
  });
  show((await answer.json()).fixed);
});
