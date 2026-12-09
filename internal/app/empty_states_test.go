package app_test

import (
	"net/url"
	"strings"
	"testing"
)

func TestEmptyBoardsSayHowToStartUntilTheyHaveSomething(t *testing.T) {
	t.Parallel()
	h := household(t)
	pages := []struct{ path, empty string }{
		{"/todos", "No columns yet"},
		{"/lists", "No lists yet"},
		{"/chores", "No Chores yet"},
	}
	for _, p := range pages {
		if _, page := h.Get(t, p.path); !strings.Contains(page, p.empty) {
			t.Errorf("empty %s doesn't say %q", p.path, p.empty)
		}
	}

	post(t, h, "/todo-columns", url.Values{"name": {"House"}})
	post(t, h, "/lists", url.Values{"name": {"Groceries"}})
	post(t, h, "/chores", chore("Dishes", "daily", "each", "5", "2"))
	for _, p := range pages {
		if _, page := h.Get(t, p.path); strings.Contains(page, p.empty) {
			t.Errorf("%s still says %q with something on it", p.path, p.empty)
		}
	}
}
