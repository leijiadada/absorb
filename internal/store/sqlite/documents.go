package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"absorb-agent/internal/store/storage"
)

// documents 表与 document_contents 表的 SQLite 实现（无外键，时间戳为 Unix 秒）。

const documentCols = `id, app_name, user_id, url, title, summary_text, summary_session_id,
	summary_event_id, created_at, updated_at`

// scanDocument 读出一行 documents。
func scanDocument(sc scanner) (*storage.Document, error) {
	var d storage.Document
	var created, updated int64
	if err := sc.Scan(&d.ID, &d.AppName, &d.UserID, &d.URL, &d.Title, &d.SummaryText,
		&d.SummarySessionID, &d.SummaryEventID, &created, &updated); err != nil {
		return nil, err
	}
	d.CreatedAt = time.Unix(created, 0)
	d.UpdatedAt = time.Unix(updated, 0)
	return &d, nil
}

// UpsertDocument 同 (app,user,url) 取或建文档锚点：INSERT OR IGNORE 未命中
// （唯一索引拦下重复 URL）时回读既有行；title 变化时刷新。
func (ss *sqliteStore) UpsertDocument(ctx context.Context, app, user, url, title string) (*storage.Document, error) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	now := time.Now().Unix()
	res, err := ss.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO documents(`+documentCols+`)
		 VALUES(?,?,?,?,?,?,?,?,?,?)`,
		uuid.NewString(), app, user, url, title, "", "", "", now, now)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// 已存在：回读，并在标题变化时刷新（页面改标题是常态，锚点跟最新）
		if _, err := ss.db.ExecContext(ctx,
			`UPDATE documents SET title=?, updated_at=? WHERE app_name=? AND user_id=? AND url=? AND title<>?`,
			title, now, app, user, url, title); err != nil {
			return nil, err
		}
	}
	row := ss.db.QueryRowContext(ctx,
		`SELECT `+documentCols+` FROM documents WHERE app_name=? AND user_id=? AND url=?`,
		app, user, url)
	return scanDocument(row)
}

// FindDocumentByURL 按 (app,user,url) 只读查询文档锚点；查无返回 (nil, nil)。
func (ss *sqliteStore) FindDocumentByURL(ctx context.Context, app, user, url string) (*storage.Document, error) {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	row := ss.db.QueryRowContext(ctx,
		`SELECT `+documentCols+` FROM documents WHERE app_name=? AND user_id=? AND url=?`,
		app, user, url)
	d, err := scanDocument(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// SaveDocumentContent 按 (app,user,url) 覆盖写文档提取正文，updated_at 由本层填充。
func (ss *sqliteStore) SaveDocumentContent(ctx context.Context, app, user string, dc *storage.DocumentContent) error {
	if dc == nil {
		return errors.New("documents: nil content")
	}
	now := time.Now().Unix()
	ss.mu.Lock()
	defer ss.mu.Unlock()
	_, err := ss.db.ExecContext(ctx,
		`INSERT INTO document_contents
			(app_name, user_id, url, content_text, char_count, content_type, byte_size,
			 content_hash, extraction_status, extraction_version, truncated, heading_marks, fetched_at, updated_at)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(app_name, user_id, url) DO UPDATE SET
			content_text=excluded.content_text, char_count=excluded.char_count,
			content_type=excluded.content_type, byte_size=excluded.byte_size,
			content_hash=excluded.content_hash, extraction_status=excluded.extraction_status,
			extraction_version=excluded.extraction_version, truncated=excluded.truncated,
			heading_marks=excluded.heading_marks,
			fetched_at=excluded.fetched_at, updated_at=excluded.updated_at`,
		app, user, dc.URL, dc.ContentText, dc.CharCount, dc.ContentType, dc.ByteSize,
		dc.ContentHash, dc.ExtractionStatus, dc.ExtractionVersion, dc.Truncated,
		dc.HeadingMarks, dc.FetchedAt.Unix(), now)
	return err
}

// LoadDocumentContent 读取文档提取正文；无缓存返回 (nil, nil)（宁缺勿错，
// 调用方按未准备处理，不回退其他文档）。
func (ss *sqliteStore) LoadDocumentContent(ctx context.Context, app, user, url string) (*storage.DocumentContent, error) {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	var dc storage.DocumentContent
	var fetched, updated int64
	err := ss.db.QueryRowContext(ctx,
		`SELECT url, content_text, char_count, content_type, byte_size, content_hash,
			extraction_status, extraction_version, truncated, COALESCE(heading_marks, ''), fetched_at, updated_at
		 FROM document_contents WHERE app_name=? AND user_id=? AND url=?`,
		app, user, url).Scan(&dc.URL, &dc.ContentText, &dc.CharCount, &dc.ContentType, &dc.ByteSize,
		&dc.ContentHash, &dc.ExtractionStatus, &dc.ExtractionVersion, &dc.Truncated, &dc.HeadingMarks, &fetched, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	dc.FetchedAt = time.Unix(fetched, 0)
	dc.UpdatedAt = time.Unix(updated, 0)
	return &dc, nil
}

// LoadDocumentContentByID 按 documents.id（UUID）JOIN 读取提取正文；查无返回 (nil, nil)。
func (ss *sqliteStore) LoadDocumentContentByID(ctx context.Context, app, user, documentID string) (*storage.DocumentContent, error) {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	var dc storage.DocumentContent
	var fetched, updated int64
	err := ss.db.QueryRowContext(ctx,
		`SELECT dc.url, dc.content_text, dc.char_count, dc.content_type, dc.byte_size, dc.content_hash,
			dc.extraction_status, dc.extraction_version, dc.truncated, COALESCE(dc.heading_marks, ''), dc.fetched_at, dc.updated_at
		 FROM document_contents dc
		 JOIN documents d
		   ON d.app_name = dc.app_name AND d.user_id = dc.user_id AND d.url = dc.url
		 WHERE d.app_name=? AND d.user_id=? AND d.id=?`,
		app, user, documentID).Scan(&dc.URL, &dc.ContentText, &dc.CharCount, &dc.ContentType, &dc.ByteSize,
		&dc.ContentHash, &dc.ExtractionStatus, &dc.ExtractionVersion, &dc.Truncated, &dc.HeadingMarks, &fetched, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	dc.FetchedAt = time.Unix(fetched, 0)
	dc.UpdatedAt = time.Unix(updated, 0)
	return &dc, nil
}

// SaveDocumentOCRPages 单事务批量写入/更新指定文档的页级 OCR 增量缓存。
func (ss *sqliteStore) SaveDocumentOCRPages(ctx context.Context, app, user, url string, pages []*storage.DocumentOCRPage) error {
	if len(pages) == 0 {
		return nil
	}
	now := time.Now().Unix()
	ss.mu.Lock()
	defer ss.mu.Unlock()
	tx, err := ss.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO document_ocr_pages
			(app_name, user_id, url, page_no, file_hash, source, text, avg_score, ocr_version, updated_at)
		 VALUES (?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(app_name, user_id, url, page_no) DO UPDATE SET
			file_hash=excluded.file_hash, source=excluded.source, text=excluded.text,
			avg_score=excluded.avg_score, ocr_version=excluded.ocr_version, updated_at=excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, p := range pages {
		if p == nil || p.PageNo <= 0 {
			continue
		}
		if _, err := stmt.ExecContext(ctx, app, user, url, p.PageNo, p.FileHash, p.Source, p.Text, p.AvgScore, p.OCRVersion, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LoadDocumentOCRPages 按 page_no 升序读取指定文档已缓存的全部 OCR 页。
func (ss *sqliteStore) LoadDocumentOCRPages(ctx context.Context, app, user, url string) ([]*storage.DocumentOCRPage, error) {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	rows, err := ss.db.QueryContext(ctx,
		`SELECT page_no, file_hash, source, text, avg_score, ocr_version, updated_at
		 FROM document_ocr_pages
		 WHERE app_name=? AND user_id=? AND url=?
		 ORDER BY page_no ASC`,
		app, user, url)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*storage.DocumentOCRPage
	for rows.Next() {
		var p storage.DocumentOCRPage
		var updated int64
		if err := rows.Scan(&p.PageNo, &p.FileHash, &p.Source, &p.Text, &p.AvgScore, &p.OCRVersion, &updated); err != nil {
			return nil, err
		}
		p.URL = url
		p.UpdatedAt = time.Unix(updated, 0)
		out = append(out, &p)
	}
	return out, rows.Err()
}
