// Each Settings card saves on its own, so leaving with a changed, unsaved form warns first.
(() => {
	const dirty = new Set();
	const main = document.querySelector("main");
	// Unnamed fields, such as the Immich picker's search, aren't settings.
	const mark = event => { if (event.target.name && event.target.form) dirty.add(event.target.form); };
	main.addEventListener("input", mark);
	main.addEventListener("change", mark);
	main.addEventListener("submit", event => dirty.delete(event.target));
	window.addEventListener("beforeunload", event => { if (dirty.size) event.preventDefault(); });
})();
