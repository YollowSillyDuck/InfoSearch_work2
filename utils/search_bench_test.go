package utils

import (
	"fmt"
	"ginchat/models"
	"testing"
)

func BenchmarkFirstPage(b *testing.B) {
	docs := make([]models.Document, 10000)
	for i := range docs {
		docs[i].ID = uint(i + 1)
		docs[i].Title = fmt.Sprintf("search article %d", i)
		docs[i].Content = "information retrieval with inverted index"
		if i%1000 == 0 {
			docs[i].Content += " rare"
		}
	}
	idx := NewInvertedIndex()
	idx.Build(docs)
	for _, q := range []string{"rare", "search", "missing"} {
		b.Run(q, func(b *testing.B) {
			req := models.SearchRequest{Query: q, Page: 1, PageSize: 20}
			for b.Loop() {
				results, _ := idx.SearchPage(req)

				if len(results) != map[string]int{"rare": 10, "search": 20, "missing": 0}[q] {
					b.Fatal(len(results))
				}
			}
		})
	}
}
