package main

import (
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	_ "github.com/mattn/go-sqlite3"
)

var (
	db          *sql.DB
	validTypes  = map[string]bool{"快递": true, "大件": true, "冷链": true, "文件": true}
	validStatus = map[string]bool{"已收件": true, "运输中": true, "派送中": true, "已签收": true, "异常": true}
)

const (
	overdueExpr = `CASE WHEN status != '已签收' AND julianday('now','localtime') - julianday(created_at) > 7 THEN 1 ELSE 0 END AS is_overdue`
	baseSelect  = `SELECT id, waybill, sender, receiver, receiver_phone, weight, type, status, created_at, updated_at, ` + overdueExpr + ` FROM parcels`
)

func initDB(dbPath string) error {
	var err error
	db, err = sql.Open("sqlite3", dbPath+"?_loc=auto")
	if err != nil {
		return err
	}
	schema := `
	CREATE TABLE IF NOT EXISTS parcels (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		waybill TEXT NOT NULL UNIQUE,
		sender TEXT NOT NULL,
		receiver TEXT NOT NULL,
		receiver_phone TEXT NOT NULL,
		weight REAL NOT NULL,
		type TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT '已收件',
		created_at DATETIME NOT NULL DEFAULT (datetime('now','localtime')),
		updated_at DATETIME NOT NULL DEFAULT (datetime('now','localtime'))
	);`
	_, err = db.Exec(schema)
	return err
}

type Parcel struct {
	ID            int     `json:"id"`
	Waybill       string  `json:"waybill"`
	Sender        string  `json:"sender"`
	Receiver      string  `json:"receiver"`
	ReceiverPhone string  `json:"receiver_phone"`
	Weight        float64 `json:"weight"`
	Type          string  `json:"type"`
	Status        string  `json:"status"`
	IsOverdue     bool    `json:"is_overdue"`
	CreatedAt     string  `json:"created_at"`
	UpdatedAt     string  `json:"updated_at"`
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func createParcel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	var p Parcel
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "请求数据格式错误")
		return
	}
	if !validTypes[p.Type] {
		writeError(w, http.StatusBadRequest, "类型必须为：快递/大件/冷链/文件")
		return
	}
	if p.Waybill == "" || p.Sender == "" || p.Receiver == "" || p.ReceiverPhone == "" || p.Weight <= 0 {
		writeError(w, http.StatusBadRequest, "所有字段均为必填且重量必须大于0")
		return
	}
	result, err := db.Exec(
		"INSERT INTO parcels (waybill, sender, receiver, receiver_phone, weight, type) VALUES (?, ?, ?, ?, ?, ?)",
		p.Waybill, p.Sender, p.Receiver, p.ReceiverPhone, p.Weight, p.Type,
	)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			writeError(w, http.StatusConflict, "运单号已存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "数据库写入失败")
		return
	}
	id, _ := result.LastInsertId()
	p.ID = int(id)
	p.Status = "已收件"

	var createdAt, updatedAt string
	var isOverdue int
	row := db.QueryRow(baseSelect+" WHERE id = ?", id)
	row.Scan(&p.ID, &p.Waybill, &p.Sender, &p.Receiver, &p.ReceiverPhone, &p.Weight, &p.Type, &p.Status, &createdAt, &updatedAt, &isOverdue)
	p.CreatedAt = createdAt
	p.UpdatedAt = updatedAt
	p.IsOverdue = isOverdue == 1

	writeJSON(w, http.StatusCreated, p)
}

func updateStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	path := r.URL.Path
	prefix := "/api/parcels/"
	suffix := "/status"
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, suffix) {
		writeError(w, http.StatusBadRequest, "路径格式错误")
		return
	}
	idStr := strings.TrimSuffix(strings.TrimPrefix(path, prefix), suffix)
	id, err := strconv.Atoi(idStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的包裹ID")
		return
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "请求数据格式错误")
		return
	}
	if !validStatus[body.Status] {
		writeError(w, http.StatusBadRequest, "状态必须为：已收件/运输中/派送中/已签收/异常")
		return
	}
	res, err := db.Exec(
		"UPDATE parcels SET status = ?, updated_at = datetime('now','localtime') WHERE id = ?",
		body.Status, id,
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "数据库更新失败")
		return
	}
	rowsAffected, _ := res.RowsAffected()
	if rowsAffected == 0 {
		writeError(w, http.StatusNotFound, "包裹不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "状态更新成功"})
}

func searchParcels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	q := r.URL.Query().Get("q")
	if q == "" {
		writeError(w, http.StatusBadRequest, "请提供搜索关键词")
		return
	}
	keyword := "%" + q + "%"
	rows, err := db.Query(
		baseSelect+" WHERE waybill LIKE ? OR receiver LIKE ? ORDER BY updated_at DESC",
		keyword, keyword,
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "数据库查询失败")
		return
	}
	defer rows.Close()
	var parcels []Parcel
	for rows.Next() {
		var p Parcel
		var isOverdue int
		rows.Scan(&p.ID, &p.Waybill, &p.Sender, &p.Receiver, &p.ReceiverPhone, &p.Weight, &p.Type, &p.Status, &p.CreatedAt, &p.UpdatedAt, &isOverdue)
		p.IsOverdue = isOverdue == 1
		parcels = append(parcels, p)
	}
	if parcels == nil {
		parcels = []Parcel{}
	}
	writeJSON(w, http.StatusOK, parcels)
}

func todayStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	var received int
	var signed int
	row := db.QueryRow("SELECT COUNT(*) FROM parcels WHERE date(created_at) = date('now','localtime')")
	row.Scan(&received)
	row = db.QueryRow("SELECT COUNT(*) FROM parcels WHERE status = '已签收' AND date(updated_at) = date('now','localtime')")
	row.Scan(&signed)
	writeJSON(w, http.StatusOK, map[string]int{
		"received_today": received,
		"signed_today":   signed,
	})
}

func abnormalParcels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	rows, err := db.Query(
		baseSelect+" WHERE status = '异常' ORDER BY updated_at DESC",
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "数据库查询失败")
		return
	}
	defer rows.Close()
	var parcels []Parcel
	for rows.Next() {
		var p Parcel
		var isOverdue int
		rows.Scan(&p.ID, &p.Waybill, &p.Sender, &p.Receiver, &p.ReceiverPhone, &p.Weight, &p.Type, &p.Status, &p.CreatedAt, &p.UpdatedAt, &isOverdue)
		p.IsOverdue = isOverdue == 1
		parcels = append(parcels, p)
	}
	if parcels == nil {
		parcels = []Parcel{}
	}
	writeJSON(w, http.StatusOK, parcels)
}

func overdueParcels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		return
	}
	rows, err := db.Query(
		baseSelect+" WHERE status != '已签收' AND julianday('now','localtime') - julianday(created_at) > 7 ORDER BY created_at ASC",
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "数据库查询失败")
		return
	}
	defer rows.Close()
	var parcels []Parcel
	for rows.Next() {
		var p Parcel
		var isOverdue int
		rows.Scan(&p.ID, &p.Waybill, &p.Sender, &p.Receiver, &p.ReceiverPhone, &p.Weight, &p.Type, &p.Status, &p.CreatedAt, &p.UpdatedAt, &isOverdue)
		p.IsOverdue = isOverdue == 1
		parcels = append(parcels, p)
	}
	if parcels == nil {
		parcels = []Parcel{}
	}
	writeJSON(w, http.StatusOK, parcels)
}

func registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/parcels", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			createParcel(w, r)
		case http.MethodGet:
			searchParcels(w, r)
		default:
			writeError(w, http.StatusMethodNotAllowed, "方法不允许")
		}
	})
	mux.HandleFunc("/api/parcels/", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if strings.HasSuffix(path, "/status") {
			updateStatus(w, r)
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/api/stats/today", todayStats)
	mux.HandleFunc("/api/parcels/abnormal", abnormalParcels)
	mux.HandleFunc("/api/parcels/overdue", overdueParcels)
}

func main() {
	port := flag.Int("port", 8200, "服务端口")
	flag.Parse()
	if err := initDB("parcels.db"); err != nil {
		log.Fatalf("数据库初始化失败: %v", err)
	}
	defer db.Close()
	mux := http.NewServeMux()
	registerRoutes(mux)
	mux.Handle("/", http.FileServer(http.Dir("static")))
	addr := fmt.Sprintf(":%d", *port)
	log.Printf("包裹管理系统已启动，访问 http://localhost:%d", *port)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("服务启动失败: %v", err)
	}
}
