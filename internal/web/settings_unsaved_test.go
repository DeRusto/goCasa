package web_test

import (
	"testing"

	"github.com/DeRusto/goCasa/internal/web"
	"github.com/dop251/goja"
)

const fakeSettingsPage = `
function target() {
	return { listeners: {}, addEventListener(event, handler) { (this.listeners[event] ||= []).push(handler); },
		fire(event, e) { for (const h of this.listeners[event] || []) h(e); } };
}
const main = target();
const window = target();
const document = { querySelector: selector => selector === "main" ? main : null };
const household = {}, locks = {};
function leave() {
	const e = { prevented: false, preventDefault() { this.prevented = true; } };
	window.fire("beforeunload", e);
	return e.prevented;
}
`

func TestSettingsWarnsBeforeLeavingWithAnUnsavedForm(t *testing.T) {
	t.Parallel()
	src, err := web.Static.ReadFile("static/settings.js")
	if err != nil {
		t.Fatal(err)
	}
	vm := goja.New()
	run(t, vm, fakeSettingsPage)
	run(t, vm, string(src))

	got := asJSON(t, vm, `[
		leave(),
		(main.fire("input", { target: { form: household } }), leave()),
		(main.fire("change", { target: { name: "week_start", form: household } }), leave()),
		(main.fire("submit", { target: household }), leave()),
		(main.fire("change", { target: { name: "lock_todos", form: locks } }), main.fire("submit", { target: household }), leave())
	]`)
	// Unnamed fields (the Immich picker's search) aren't settings; saving one form keeps another's warning.
	if got != `[false,false,true,false,true]` {
		t.Fatalf("warned = %s", got)
	}
}
