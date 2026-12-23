// Marks the page as having JavaScript before the first paint, so the
// small-screen menu starts closed instead of flashing open (the only
// script loaded without defer; the CSP forbids inline scripts).
document.documentElement.classList.add("js");
