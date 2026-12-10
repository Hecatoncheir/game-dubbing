package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestOmniRetriesOnlyInaudibleReplies(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replies string
		seeds   []int
		wantErr error
	}{
		{"слышимый первый дубль", `{"ready":true}`, []int{14101}, nil},
		{"тишина затем речь", `{"inaudible":true} {"ready":true}`, []int{14101, 14102}, nil},
		{"три неслышимых дубля", strings.Repeat(`{"inaudible":true} `, 3), []int{14101, 14102, 14103}, ErrInaudible},
		{"нехватка памяти", `{"oom":true,"error":"CUDA"}`, []int{14101}, ErrCosyVRAM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := cosyWorker{replies: json.NewDecoder(strings.NewReader(tc.replies))}
			var seeds []int
			err := synthesizeOmni(context.Background(), cosyRequest{Text: "Конечно.", Adapter: "coupe"}, func(req cosyRequest) error {
				seeds = append(seeds, req.Seed)
				if req.Text != "Конечно." || req.Adapter != "coupe" {
					t.Fatal(req)
				}
				return worker.reply()
			})
			if !errors.Is(err, tc.wantErr) || !slices.Equal(seeds, tc.seeds) {
				t.Fatalf("seed %v, ошибка %v", seeds, err)
			}
		})
	}
}
