package web_test

import (
	"testing"

	"github.com/DeRusto/goCasa/internal/web"
	"github.com/dop251/goja"
)

const fakeImmichPicker = `
function control(props) {
	return {
		...props,
		listeners: {},
		addEventListener(event, handler) { this.listeners[event] = handler; },
		fire(event, detail) { this.listeners[event](detail); }
	};
}
function picker(names, choices) {
	const rows = names.map(name => ({ dataset: { pickName: name }, hidden: false }));
	const search = control({ value: "" });
	const summary = { textContent: "" };
	const results = { textContent: "" };
	const list = { scrollTop: 0 };
	const dialog = control({
		querySelectorAll(selector) {
			if (selector === "[data-pick-name]") return rows;
			if (selector === "input[type=radio]:checked") return choices.map(value => ({ value }));
			throw new Error(selector);
		},
		querySelector(selector) {
			const elements = {
				"[data-picker-search]": search, "[data-picker-results]": results,
				"[data-picker-list]": list, "[data-picker-close]": control({})
			};
			return elements[selector];
		}
	});
	const trigger = control({});
	return {
		choices, rows, search, summary, results, list, dialog,
		querySelector(selector) {
			return { dialog, "[data-picker-open]": trigger, "[data-picker-summary]": summary }[selector];
		}
	};
}
const albums = picker(["Summer Trip", "Pets", "Winter Trip"], ["show", "hide", ""]);
const people = picker(["Ada", "Pat"], ["hide", ""]);
const document = { querySelectorAll: () => [albums, people] };
`

func TestImmichPickerCountsIncludeChoicesOutsideSearchResults(t *testing.T) {
	t.Parallel()
	src, err := web.Static.ReadFile("static/immich-picker.js")
	if err != nil {
		t.Fatal(err)
	}
	vm := goja.New()
	run(t, vm, fakeImmichPicker)
	run(t, vm, string(src))

	run(t, vm, `
		albums.search.value = " Trip ";
		albums.search.fire("input");
		albums.choices[2] = "show";
		albums.dialog.fire("change");
	`)
	if got := asJSON(t, vm, "[albums.rows.map(row => row.hidden), albums.results.textContent, albums.summary.textContent]"); got != `[[false,true,false],"2 of 3 available","2 shown · 1 hidden"]` {
		t.Fatalf("filtered albums and summary = %s", got)
	}

	run(t, vm, `
		people.choices[0] = "";
		people.dialog.fire("change");
		albums.search.value = "no match";
		albums.search.fire("input");
	`)
	if got := asJSON(t, vm, "[albums.results.textContent, albums.summary.textContent, people.summary.textContent]"); got != `["No matches","2 shown · 1 hidden","0 shown · 0 hidden"]` {
		t.Fatalf("empty search and separate summaries = %s", got)
	}
}
