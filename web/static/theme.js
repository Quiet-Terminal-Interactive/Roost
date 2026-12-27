(function () {
  var dark = matchMedia("(prefers-color-scheme: dark)");
  window.applyTheme = function () {
    var t = localStorage.getItem("roost-theme") || "auto";
    document.documentElement.dataset.theme = t === "auto" ? (dark.matches ? "dark" : "light") : t;
    return t;
  };
  applyTheme();
  dark.addEventListener("change", applyTheme);
})();
