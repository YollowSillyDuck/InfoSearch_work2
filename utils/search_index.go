// Package utils 提供搜索索引相关的工具函数
package utils

import (
	"container/heap"
	"ginchat/models"
	"math"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// SearchIndex 全局搜索索引实例
var SearchIndex *InvertedIndex

// SearchResult 搜索结果结构体
type SearchResult struct {
	ID          uint       `json:"id"`           // 文档ID
	Title       string     `json:"title"`        // 标题
	URL         string     `json:"url"`          // URL
	PublishedAt *time.Time `json:"published_at"` // 发布时间
	Relevance   float64    `json:"relevance"`    // 相关性得分
	Snippet     string     `json:"main_match"`   // 摘要片段
}

type InvertedIndex struct {
	lock        sync.RWMutex
	termDocs    map[string]map[uint]int
	docMeta     map[uint]*models.Document
	lengths     map[uint]int
	totalLength int
}

func NewInvertedIndex() *InvertedIndex {
	return &InvertedIndex{termDocs: make(map[string]map[uint]int), docMeta: make(map[uint]*models.Document), lengths: make(map[uint]int)}
}

// 中文索引同时保存单字与相邻双字。查询连续汉字时只用双字，减少单字误匹配。
func tokenize(text string, indexing bool) []string {
	var terms []string
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_' && r != '+' && r != '#'
	}) {
		for len(word) > 0 {
			first, _ := utf8.DecodeRuneInString(word)
			han := unicode.Is(unicode.Han, first)
			end := len(word)
			for i, r := range word {
				if unicode.Is(unicode.Han, r) != han {
					end = i
					break
				}
			}
			part := word[:end]
			word = word[end:]
			if !han {
				terms = append(terms, part)
				continue
			}
			prev := -1
			for i, r := range part {
				if prev >= 0 {
					terms = append(terms, part[prev:i+utf8.RuneLen(r)])
				}
				if indexing {
					terms = append(terms, part[i:i+utf8.RuneLen(r)])
				}
				prev = i
			}
			if !indexing && prev == 0 {
				terms = append(terms, part)
			}
		}
	}
	return terms
}

func (idx *InvertedIndex) Build(documents []models.Document) {
	next := NewInvertedIndex()
	for i := range documents {
		next.add(&documents[i])
	}
	idx.lock.Lock()
	defer idx.lock.Unlock()
	idx.termDocs, idx.docMeta, idx.lengths, idx.totalLength = next.termDocs, next.docMeta, next.lengths, next.totalLength
}

// BuildFromDB 从数据库加载已发布的文档并构建索引
func (idx *InvertedIndex) BuildFromDB() error {
	var docs []models.Document
	if err := DB.Preload("Tags").Where("status = ?", "published").Find(&docs).Error; err != nil {
		return err
	}
	idx.Build(docs)
	return nil
}

func (idx *InvertedIndex) AddDocument(doc *models.Document) {
	idx.lock.Lock()
	defer idx.lock.Unlock()
	idx.add(doc)
}

func (idx *InvertedIndex) add(doc *models.Document) {
	id := doc.ID
	if old := idx.docMeta[id]; old != nil {
		for _, field := range []string{old.Title, old.Summary, old.Content} {
			for _, term := range tokenize(field, true) {
				posting := idx.termDocs[term]
				delete(posting, id)
				if len(posting) == 0 {
					delete(idx.termDocs, term)
				}
			}
		}
		idx.totalLength -= idx.lengths[id]
	}
	snapshot := *doc
	snapshot.Tags = append([]models.Tag(nil), doc.Tags...)
	if doc.PublishedAt != nil {
		t := *doc.PublishedAt
		snapshot.PublishedAt = &t
	}
	idx.docMeta[id] = &snapshot
	length := 0
	for i, field := range []string{doc.Title, doc.Summary, doc.Content} {
		weight := 1
		if i == 0 {
			weight = 2
		}
		terms := tokenize(field, true)
		length += len(terms)
		for _, term := range terms {
			if idx.termDocs[term] == nil {
				idx.termDocs[term] = make(map[uint]int)
			}
			idx.termDocs[term][id] += weight
		}
	}
	idx.lengths[id] = length
	idx.totalLength += length
}

type hit struct {
	doc   *models.Document
	score float64
}

func (a hit) better(b hit) bool {
	if a.score != b.score {
		return a.score > b.score
	}
	x, y := a.doc.PublishedAt, b.doc.PublishedAt
	if x == nil || y == nil {
		if x != y {
			return x != nil
		}
	} else if !x.Equal(*y) {
		return x.After(*y)
	}
	return a.doc.ID < b.doc.ID
}

// 堆顶为当前保留结果中排名最靠后的文档。
type hits []hit

func (h hits) Len() int           { return len(h) }
func (h hits) Less(i, j int) bool { return h[j].better(h[i]) }
func (h hits) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *hits) Push(x any)        { *h = append(*h, x.(hit)) }
func (h *hits) Pop() any          { n := len(*h) - 1; x := (*h)[n]; *h = (*h)[:n]; return x }

func (idx *InvertedIndex) Search(req models.SearchRequest) []SearchResult {
	results, _ := idx.search(req, 0, math.MaxInt)
	return results
}

func (idx *InvertedIndex) SearchPage(req models.SearchRequest) ([]SearchResult, int) {
	page, size := max(1, req.Page), req.PageSize
	if size <= 0 {
		size = 20
	}
	if page-1 > math.MaxInt/size {
		return idx.search(req, math.MaxInt, 0)
	}
	offset := (page - 1) * size
	return idx.search(req, offset, offset+min(size, math.MaxInt-offset))
}

func (idx *InvertedIndex) search(req models.SearchRequest, offset, end int) ([]SearchResult, int) {
	terms := tokenize(req.Query, false)
	if len(terms) == 0 && strings.TrimSpace(req.Query) != "" {
		return []SearchResult{}, 0
	}
	idx.lock.RLock()
	defer idx.lock.RUnlock()
	if offset >= len(idx.docMeta) {
		end = 0
	}
	var best hits
	total := 0
	collect := func(id uint, score float64) {
		doc := idx.docMeta[id]
		if !idx.matchFilters(doc, req) {
			return
		}
		total++
		item := hit{doc, score}
		if len(best) < end {
			best = append(best, item)
			if len(best) == end {
				heap.Init(&best)
			}
		} else if end > 0 && item.better(best[0]) {
			best[0] = item
			heap.Fix(&best, 0)
		}
	}
	if len(terms) == 0 {
		for id := range idx.docMeta {
			collect(id, 0)
		}
	} else if idx.totalLength > 0 {
		// BM25 的平均长度和文档频率随增量更新即时生效。
		const k1, b = 1.2, 0.75
		n := float64(len(idx.docMeta))
		avg := float64(idx.totalLength) / n
		scores := make(map[uint]float64)
		for _, term := range terms {
			posting := idx.termDocs[term]
			df := float64(len(posting))
			idf := math.Log1p((n - df + 0.5) / (df + 0.5))
			for id, count := range posting {
				tf := float64(count)
				score := idf * tf * (k1 + 1) / (tf + k1*(1-b+b*float64(idx.lengths[id])/avg))
				if len(terms) == 1 {
					collect(id, score)
				} else {
					scores[id] += score
				}
			}
		}
		for id, score := range scores {
			collect(id, score)
		}
	}
	if len(best) < end {
		heap.Init(&best)
	}
	results := make([]SearchResult, max(0, len(best)-offset))
	for i := len(results) - 1; i >= 0; i-- {
		item := heap.Pop(&best).(hit)
		doc := item.doc
		snippet := doc.Summary
		if len(terms) > 0 {
			snippet = idx.makeSnippet(doc, terms)
		}
		results[i] = SearchResult{ID: doc.ID, Title: doc.Title, URL: doc.URL, PublishedAt: doc.PublishedAt, Relevance: math.Round(item.score*10000) / 10000, Snippet: snippet}
	}
	return results, total
}

// matchFilters 检查文档是否匹配搜索请求的过滤条件
func (idx *InvertedIndex) matchFilters(doc *models.Document, req models.SearchRequest) bool {
	if len(req.TagIDs) > 0 {
		for _, tagID := range req.TagIDs {
			match := false
			for _, tag := range doc.Tags {
				if tag.ID == tagID {
					match = true
					break
				}
			}
			if !match {
				return false
			}
		}
	}

	if !req.StartAt.IsZero() {
		if doc.PublishedAt == nil || doc.PublishedAt.Before(req.StartAt) {
			return false
		}
	}
	if !req.EndAt.IsZero() {
		if doc.PublishedAt == nil || doc.PublishedAt.After(req.EndAt) {
			return false
		}
	}
	return true
}

// makeSnippet 为文档生成搜索结果摘要片段
func (idx *InvertedIndex) makeSnippet(doc *models.Document, terms []string) string {
	for _, term := range terms {
		if snippet := idx.excerpt(doc.Title, term); snippet != "" {
			return snippet
		}
		if snippet := idx.excerpt(doc.Summary, term); snippet != "" {
			return snippet
		}
		if snippet := idx.excerpt(doc.Content, term); snippet != "" {
			return snippet
		}
	}
	if doc.Summary != "" {
		return doc.Summary
	}

	return ""
}

func (idx *InvertedIndex) excerpt(text, term string) string {
	lower := strings.ToLower(text)
	pos := strings.Index(lower, term)
	if pos < 0 {
		return ""
	}
	start := max(0, utf8.RuneCountInString(lower[:pos])-30)
	end := utf8.RuneCountInString(lower[:pos+len(term)]) + 30
	runes := []rune(text)
	snippet := strings.TrimSpace(string(runes[start:min(end, len(runes))]))
	if start > 0 {
		snippet = "..." + snippet
	}
	if end < len(runes) {
		snippet += "..."
	}
	return snippet
}
