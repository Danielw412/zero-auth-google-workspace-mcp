package docs

// The subset of the Google Docs API v1 document resource the tools read.
// Indices are UTF-16 code units; every body starts with a section break at
// index 0, so body text starts at index 1.

// Document is a documents.get answer (with includeTabsContent=true the
// content lives under Tabs; without it under the legacy top-level fields).
type Document struct {
	DocumentID string `json:"documentId"`
	Title      string `json:"title"`
	RevisionID string `json:"revisionId,omitempty"`
	Tabs       []Tab  `json:"tabs,omitempty"`
	DocumentTab
}

// Tab is one document tab with its child tabs.
type Tab struct {
	TabProperties TabProperties `json:"tabProperties"`
	ChildTabs     []Tab         `json:"childTabs,omitempty"`
	DocumentTab   *DocumentTab  `json:"documentTab,omitempty"`
}

type TabProperties struct {
	TabID        string `json:"tabId"`
	Title        string `json:"title"`
	ParentTabID  string `json:"parentTabId,omitempty"`
	Index        int    `json:"index,omitempty"`
	NestingLevel int    `json:"nestingLevel,omitempty"`
}

// DocumentTab is the content of one tab (or of a legacy single-tab document).
type DocumentTab struct {
	Body              *Body                   `json:"body,omitempty"`
	Headers           map[string]Segment      `json:"headers,omitempty"`
	Footers           map[string]Segment      `json:"footers,omitempty"`
	Footnotes         map[string]Segment      `json:"footnotes,omitempty"`
	DocumentStyle     *DocumentStyle          `json:"documentStyle,omitempty"`
	Lists             map[string]List         `json:"lists,omitempty"`
	NamedRanges       map[string]NamedRanges  `json:"namedRanges,omitempty"`
	InlineObjects     map[string]InlineObject `json:"inlineObjects,omitempty"`
	PositionedObjects map[string]any          `json:"positionedObjects,omitempty"`
}

func (t *DocumentTab) content() []Element {
	if t == nil || t.Body == nil {
		return nil
	}
	return t.Body.Content
}

type Body struct {
	Content []Element `json:"content"`
}

// Segment is a header, footer or footnote.
type Segment struct {
	HeaderID   string    `json:"headerId,omitempty"`
	FooterID   string    `json:"footerId,omitempty"`
	FootnoteID string    `json:"footnoteId,omitempty"`
	Content    []Element `json:"content"`
}

// Element is a structural element of a body, cell or segment.
type Element struct {
	StartIndex      int             `json:"startIndex,omitempty"`
	EndIndex        int             `json:"endIndex,omitempty"`
	Paragraph       *Paragraph      `json:"paragraph,omitempty"`
	Table           *Table          `json:"table,omitempty"`
	SectionBreak    *SectionBreak   `json:"sectionBreak,omitempty"`
	TableOfContents *TableOfContent `json:"tableOfContents,omitempty"`
}

type Paragraph struct {
	Elements                     []ParagraphElement `json:"elements"`
	ParagraphStyle               ParagraphStyle     `json:"paragraphStyle"`
	Bullet                       *Bullet            `json:"bullet,omitempty"`
	PositionedObjectIDs          []string           `json:"positionedObjectIds,omitempty"`
	SuggestedPositionedObjectIDs map[string]any     `json:"suggestedPositionedObjectIds,omitempty"`
}

type ParagraphStyle struct {
	NamedStyleType string `json:"namedStyleType,omitempty"`
	HeadingID      string `json:"headingId,omitempty"`
	Alignment      string `json:"alignment,omitempty"`
}

type Bullet struct {
	ListID       string `json:"listId"`
	NestingLevel int    `json:"nestingLevel,omitempty"`
}

// ParagraphElement is one run or inline object of a paragraph. Every kind
// occupies its startIndex..endIndex span, including kinds not listed here.
type ParagraphElement struct {
	StartIndex          int          `json:"startIndex,omitempty"`
	EndIndex            int          `json:"endIndex,omitempty"`
	TextRun             *TextRun     `json:"textRun,omitempty"`
	InlineObjectElement *InlineRef   `json:"inlineObjectElement,omitempty"`
	FootnoteReference   *FootnoteRef `json:"footnoteReference,omitempty"`
	HorizontalRule      *struct{}    `json:"horizontalRule,omitempty"`
	PageBreak           *struct{}    `json:"pageBreak,omitempty"`
	ColumnBreak         *struct{}    `json:"columnBreak,omitempty"`
	Equation            *struct{}    `json:"equation,omitempty"`
	AutoText            *struct {
		Type string `json:"type"`
	} `json:"autoText,omitempty"`
	Person *struct {
		PersonProperties struct {
			Name  string `json:"name"`
			Email string `json:"email"`
		} `json:"personProperties"`
	} `json:"person,omitempty"`
	RichLink *struct {
		RichLinkProperties struct {
			Title string `json:"title"`
			URI   string `json:"uri"`
		} `json:"richLinkProperties"`
	} `json:"richLink,omitempty"`
	DateElement *struct {
		DateElementProperties struct {
			DisplayText string `json:"displayText"`
			Timestamp   string `json:"timestamp"`
		} `json:"dateElementProperties"`
	} `json:"dateElement,omitempty"`
}

type TextRun struct {
	Content   string    `json:"content"`
	TextStyle TextStyle `json:"textStyle"`
}

type TextStyle struct {
	Bold               bool           `json:"bold,omitempty"`
	Italic             bool           `json:"italic,omitempty"`
	Underline          bool           `json:"underline,omitempty"`
	Strikethrough      bool           `json:"strikethrough,omitempty"`
	BaselineOffset     string         `json:"baselineOffset,omitempty"`
	Link               *Link          `json:"link,omitempty"`
	WeightedFontFamily *FontFamily    `json:"weightedFontFamily,omitempty"`
	ForegroundColor    *OptionalColor `json:"foregroundColor,omitempty"`
}

type FontFamily struct {
	FontFamily string `json:"fontFamily"`
	Weight     int    `json:"weight,omitempty"`
}

type OptionalColor struct {
	Color *struct {
		RGBColor *RGB `json:"rgbColor,omitempty"`
	} `json:"color,omitempty"`
}

type RGB struct {
	Red   float64 `json:"red,omitempty"`
	Green float64 `json:"green,omitempty"`
	Blue  float64 `json:"blue,omitempty"`
}

// Link is a text link: an external URL or a heading, bookmark or tab of the
// document (legacy headingId/bookmarkId or nested heading/bookmark forms).
type Link struct {
	URL        string     `json:"url,omitempty"`
	HeadingID  string     `json:"headingId,omitempty"`
	BookmarkID string     `json:"bookmarkId,omitempty"`
	TabID      string     `json:"tabId,omitempty"`
	Heading    *LinkPlace `json:"heading,omitempty"`
	Bookmark   *LinkPlace `json:"bookmark,omitempty"`
}

type LinkPlace struct {
	ID    string `json:"id"`
	TabID string `json:"tabId,omitempty"`
}

type InlineRef struct {
	InlineObjectID string `json:"inlineObjectId"`
}

type FootnoteRef struct {
	FootnoteID     string `json:"footnoteId"`
	FootnoteNumber string `json:"footnoteNumber,omitempty"`
}

type Table struct {
	Rows      int        `json:"rows,omitempty"`
	Columns   int        `json:"columns,omitempty"`
	TableRows []TableRow `json:"tableRows"`
}

type TableRow struct {
	StartIndex int         `json:"startIndex,omitempty"`
	EndIndex   int         `json:"endIndex,omitempty"`
	TableCells []TableCell `json:"tableCells"`
}

type TableCell struct {
	StartIndex int       `json:"startIndex,omitempty"`
	EndIndex   int       `json:"endIndex,omitempty"`
	Content    []Element `json:"content"`
}

type SectionBreak struct {
	SectionStyle map[string]any `json:"sectionStyle,omitempty"`
}

type TableOfContent struct {
	Content []Element `json:"content"`
}

// DocumentStyle holds the header/footer segment IDs of a tab.
type DocumentStyle struct {
	DefaultHeaderID          string `json:"defaultHeaderId,omitempty"`
	DefaultFooterID          string `json:"defaultFooterId,omitempty"`
	FirstPageHeaderID        string `json:"firstPageHeaderId,omitempty"`
	FirstPageFooterID        string `json:"firstPageFooterId,omitempty"`
	EvenPageHeaderID         string `json:"evenPageHeaderId,omitempty"`
	EvenPageFooterID         string `json:"evenPageFooterId,omitempty"`
	UseFirstPageHeaderFooter bool   `json:"useFirstPageHeaderFooter,omitempty"`
	UseEvenPageHeaderFooter  bool   `json:"useEvenPageHeaderFooter,omitempty"`
}

type List struct {
	ListProperties struct {
		NestingLevels []struct {
			GlyphType   string  `json:"glyphType,omitempty"`
			GlyphSymbol *string `json:"glyphSymbol,omitempty"`
		} `json:"nestingLevels"`
	} `json:"listProperties"`
}

type NamedRanges struct {
	Name        string `json:"name"`
	NamedRanges []struct {
		NamedRangeID string `json:"namedRangeId"`
		Ranges       []struct {
			StartIndex int    `json:"startIndex,omitempty"`
			EndIndex   int    `json:"endIndex,omitempty"`
			SegmentID  string `json:"segmentId,omitempty"`
			TabID      string `json:"tabId,omitempty"`
		} `json:"ranges"`
	} `json:"namedRanges"`
}

type InlineObject struct {
	InlineObjectProperties struct {
		EmbeddedObject struct {
			Title           string `json:"title,omitempty"`
			Description     string `json:"description,omitempty"`
			ImageProperties *struct {
				ContentURI string `json:"contentUri,omitempty"`
			} `json:"imageProperties,omitempty"`
		} `json:"embeddedObject"`
	} `json:"inlineObjectProperties"`
}

// ---------------------------------------------------------------------------
// Tabs

// tabRef is one document tab of a flattened tab tree.
type tabRef struct {
	ID, Title string
	Level     int
	Doc       *DocumentTab
}

// documentTabs flattens the tab tree depth-first, keeping only tabs with
// document content. A legacy response without tabs becomes one tab.
func (d *Document) documentTabs() []tabRef {
	var out []tabRef
	var walk func(tabs []Tab, level int)
	walk = func(tabs []Tab, level int) {
		for i := range tabs {
			t := &tabs[i]
			if t.DocumentTab != nil {
				out = append(out, tabRef{ID: t.TabProperties.TabID, Title: t.TabProperties.Title, Level: level, Doc: t.DocumentTab})
			}
			walk(t.ChildTabs, level+1)
		}
	}
	walk(d.Tabs, 0)
	if len(out) == 0 && len(d.Tabs) == 0 {
		out = append(out, tabRef{Title: d.Title, Doc: &d.DocumentTab})
	}
	return out
}

// findTab returns the tab with this ID anywhere in the tree (nil if absent).
func (d *Document) findTab(id string) *Tab {
	var walk func(tabs []Tab) *Tab
	walk = func(tabs []Tab) *Tab {
		for i := range tabs {
			if tabs[i].TabProperties.TabID == id {
				return &tabs[i]
			}
			if t := walk(tabs[i].ChildTabs); t != nil {
				return t
			}
		}
		return nil
	}
	return walk(d.Tabs)
}

// tabTree summarizes the tab tree for tool output.
func tabTree(tabs []Tab) []map[string]any {
	out := []map[string]any{}
	for _, t := range tabs {
		m := map[string]any{"tab_id": t.TabProperties.TabID, "title": t.TabProperties.Title}
		if len(t.ChildTabs) > 0 {
			m["child_tabs"] = tabTree(t.ChildTabs)
		}
		out = append(out, m)
	}
	return out
}
