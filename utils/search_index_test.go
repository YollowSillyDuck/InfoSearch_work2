package utils

import (
	"ginchat/models"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTermsAndUpdates(t *testing.T) {
	idx := NewInvertedIndex()
	doc := models.Document{Content: strings.Repeat("中文a", 25) + "信息检索，Go！" + strings.Repeat("中文b", 25)}
	doc.ID = 1
	idx.AddDocument(&doc)
	for _, q := range []string{"检索", "检", "GO", "信息检索"} {
		got := idx.Search(models.SearchRequest{Query: q})
		if len(got) != 1 || !utf8.ValidString(got[0].Snippet) || !strings.Contains(strings.ToLower(got[0].Snippet), strings.ToLower(q)) {
			t.Fatalf("%s: %+v", q, got)
		}
	}
	doc.Content = "replacement"
	idx.AddDocument(&doc)
	for _, q := range []string{"信息", "go", "，！"} {
		if len(idx.Search(models.SearchRequest{Query: q})) != 0 {
			t.Fatal(q)
		}
	}
	fresh := NewInvertedIndex()
	fresh.Build([]models.Document{doc})
	req := models.SearchRequest{Query: "replacement"}
	if len(idx.Search(req)) != 1 || !reflect.DeepEqual(idx.Search(req), fresh.Search(req)) {
		t.Fatal("incremental index differs from rebuild")
	}
}

func TestRankingAndPages(t *testing.T) {
	docs := make([]models.Document, 37)
	now := time.Now()
	for i := range docs {
		docs[i].ID = uint(i + 1)
		docs[i].Content = "search"
		if i%2 == 1 {
			docs[i].PublishedAt = &now
		}
	}
	docs[0].Title = "search"
	docs[0].Content = ""
	idx := NewInvertedIndex()
	idx.Build(docs)
	req := models.SearchRequest{Query: "search missing", PageSize: 5}
	all := idx.Search(req)
	if len(all) != 37 || all[0].ID != 1 || all[1].ID != 2 || all[2].ID != 4 || all[19].ID != 3 {
		t.Fatal(all)
	}
	for page := 1; page <= 9; page++ {
		req.Page = page
		got, total := idx.SearchPage(req)
		want := all[min((page-1)*5, 37):min(page*5, 37)]
		if total != 37 || !reflect.DeepEqual(got, want) {
			t.Fatal(page, got)
		}
	}
	req.Page = math.MaxInt
	if got, total := idx.SearchPage(req); len(got) != 0 || total != 37 {
		t.Fatal(got, total)
	}
}

func TestFilters(t *testing.T) {
	now := time.Now()
	tags := make([]models.Tag, 2)
	tags[0].ID = 1
	tags[1].ID = 2
	docs := []models.Document{{Tags: tags[:1], PublishedAt: &now}, {Tags: tags, PublishedAt: &now}, {Tags: tags}}
	for i := range docs {
		docs[i].ID = uint(i + 1)
		docs[i].Title = "test"
	}
	idx := NewInvertedIndex()
	idx.Build(docs)
	for _, q := range []string{"", "test"} {
		got, total := idx.SearchPage(models.SearchRequest{Query: q, TagIDs: []uint{1, 2}, StartAt: now, EndAt: now})
		if total != 1 || len(got) != 1 || got[0].ID != 2 {
			t.Fatal(got, total)
		}
	}
}
