(() => {
	for (const picker of document.querySelectorAll("[data-immich-picker]")) {
		const dialog = picker.querySelector("dialog");
		if (!dialog) continue;

		const trigger = picker.querySelector("[data-picker-open]");
		const summary = picker.querySelector("[data-picker-summary]");
		const search = dialog.querySelector("[data-picker-search]");
		const results = dialog.querySelector("[data-picker-results]");
		const list = dialog.querySelector("[data-picker-list]");
		const rows = Array.from(dialog.querySelectorAll("[data-pick-name]"), row => ({
			row, name: row.dataset.pickName.toLowerCase()
		}));

		trigger.addEventListener("click", () => dialog.showModal());
		dialog.querySelector("[data-picker-close]").addEventListener("click", () => dialog.close());
		dialog.addEventListener("close", () => trigger.focus());

		// Enter in the search box must not submit the Settings form.
		search.addEventListener("keydown", event => {
			if (event.key === "Enter" && !event.isComposing) event.preventDefault();
		});
		search.addEventListener("input", () => {
			const query = search.value.trim().toLowerCase();
			let visible = 0;
			for (const { row, name } of rows) {
				const matches = name.includes(query);
				row.hidden = !matches;
				if (matches) visible++;
			}
			results.textContent = visible === 0 ? "No matches" : `${query ? visible + " of " : ""}${rows.length} available`;
			list.scrollTop = 0;
		});

		dialog.addEventListener("change", () => {
			let shown = 0, hidden = 0;
			for (const choice of dialog.querySelectorAll("input[type=radio]:checked")) {
				if (choice.value === "show") shown++;
				if (choice.value === "hide") hidden++;
			}
			summary.textContent = `${shown} shown · ${hidden} hidden`;
		});
	}
})();
