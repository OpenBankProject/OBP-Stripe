/* Fetch prices and update the form */
fetch("/config")
  .then(r => r.json())
  .then(({basicPrice, proPrice}) => {
    const basicPriceInput = document.querySelector('#basicPrice');
    basicPriceInput.value = basicPrice;
    const proPriceInput = document.querySelector('#proPrice');
    proPriceInput.value = proPrice;
    //updateDisplayPrices();
  })




function getNextSelector (elem, selector) {
  var sibling = elem.nextElementSibling;
  
  if (!selector) return sibling;
  
  while (sibling) {
    if (sibling.getAttribute("class") == "price") return sibling;
    sibling = sibling.nextElementSibling;
  }
}

function updateDisplayPrices (basicPriceValue, proPriceValue) {
  const basicPriceDisplay = getNextSelector(basicPriceInput, ".price");
  basicPriceDisplay.innerHTML = `€${basicPriceValue}`;
  const proPriceDisplay = getNextSelector(proPriceInput, ".price");
  proPriceDisplay.innerHTML = `€${proPriceValue}`;
}