/* Fetch prices and update the form */
fetch("/config")
  .then((r) => r.json())
  .then(
    ({
      basicPrice,
      basicAmount,
      basicCurrency,
      studentPrice,
      studentAmount,
      studentCurrency,
      proPrice,
      proAmount,
      proCurrency,
    }) => {
      console.log("Fetched prices:", {
        basicPrice,
        basicAmount,
        basicCurrency,
        studentPrice,
        studentAmount,
        studentCurrency,
        proPrice,
        proAmount,
        proCurrency,
      });

      const basicPriceInput = document.querySelector("#basicPrice");
      const studentPriceInput = document.querySelector("#studentPrice");
      const proPriceInput = document.querySelector("#proPrice");

      console.log("Input elements found:", {
        basicPriceInput,
        studentPriceInput,
        proPriceInput,
      });

      if (basicPriceInput) basicPriceInput.value = basicPrice;
      if (studentPriceInput) studentPriceInput.value = studentPrice;
      if (proPriceInput) proPriceInput.value = proPrice;

      console.log(
        "Student price input value:",
        studentPriceInput ? studentPriceInput.value : "element not found",
      );

      // Update display prices with actual Stripe prices
      if (basicPriceInput)
        updateDisplayPrices(basicPriceInput, basicAmount, basicCurrency);
      if (studentPriceInput)
        updateDisplayPrices(studentPriceInput, studentAmount, studentCurrency);
      if (proPriceInput)
        updateDisplayPrices(proPriceInput, proAmount, proCurrency);
    },
  )
  .catch((error) => {
    console.error("Error fetching config:", error);
  });

function getNextSelector(elem, selector) {
  var sibling = elem.nextElementSibling;

  if (!selector) return sibling;

  while (sibling) {
    if (sibling.getAttribute("class") == "price") return sibling;
    sibling = sibling.nextElementSibling;
  }
}

function updateDisplayPrices(priceInput, amount, currency) {
  const priceDisplay = getNextSelector(priceInput, ".price");
  if (priceDisplay && amount) {
    // Convert amount from cents to dollars/euros
    const displayAmount = (amount / 100).toFixed(2);
    // Format currency symbol
    const currencySymbol = currency.toLowerCase() === "eur" ? "€" : "$";
    priceDisplay.innerHTML = `${currencySymbol}${displayAmount}`;
  }
}
