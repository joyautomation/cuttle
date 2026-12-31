package store

import "testing"

func TestNextN(t *testing.T) {
	rounds := func(ns ...int) (out []Round) {
		for _, n := range ns {
			out = append(out, Round{N: n})
		}
		return out
	}
	for name, c := range map[string]struct {
		r    Request
		want int
	}{
		"the first":                            {Request{}, 1},
		"after two":                            {Request{Rounds: rounds(1, 2)}, 3},
		"answered, and there still":            {Request{Rounds: rounds(1, 2), Answers: []Answer{{Round: 1}}}, 3},
		"answered, and dropped":                {Request{Rounds: rounds(1), Answers: []Answer{{Round: 2}, {Round: 2}}}, 3},
		"two dropped, the later answered last": {Request{Rounds: rounds(1), Answers: []Answer{{Round: 2}, {Round: 4}}}, 5},
		"two dropped, the earlier last":        {Request{Rounds: rounds(1), Answers: []Answer{{Round: 3}, {Round: 2}}}, 4},
		"a number left out before":             {Request{Rounds: rounds(1, 3), Answers: []Answer{{Round: 2}}}, 4},
	} {
		if got := c.r.NextN(); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}
