package admin

import (
	"net/http"
	"time"
)

// Trang rời đi: tải toàn bộ dữ liệu và đóng cửa hàng.

func (u *ui) leave(w http.ResponseWriter, r *http.Request, p page) {
	c, err := u.svc.Closing(r.Context(), p.Merchant.ID)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "privacy", c
	u.render(w, r, statusFor(p), "leave.html", p)
}

func (u *ui) exportAll(w http.ResponseWriter, r *http.Request, p page) {
	rc := http.NewResponseController(w)
	alive := func() { rc.SetWriteDeadline(time.Now().Add(time.Minute)) }
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="du-lieu-`+p.Merchant.Code+`.zip"`)
	if err := u.svc.Export(r.Context(), p.User.Actor(), p.Merchant.ID, w, alive); err != nil {
		u.log.Error("xuất dữ liệu dở dang", "err", err)
		panic(http.ErrAbortHandler) // ngắt kết nối để trình duyệt báo lỗi, không để file thiếu trông như đủ
	}
}

func (u *ui) closeShop(w http.ResponseWriter, r *http.Request, p page) {
	u.closing(w, r, p, "closing", u.svc.Close(r.Context(), p.User.Actor(), p.Merchant.ID, r.PostFormValue("confirm")))
}

func (u *ui) cancelClose(w http.ResponseWriter, r *http.Request, p page) {
	u.closing(w, r, p, "close_cancelled", u.svc.CancelClose(r.Context(), p.User.Actor(), p.Merchant.ID))
}

func (u *ui) closing(w http.ResponseWriter, r *http.Request, p page, msg string, err error) {
	if err == nil {
		done(w, r, p.base()+"/leave", msg)
		return
	}
	var ok bool
	if p.Err, ok = userError(err); !ok {
		u.fail(w, r, p, err)
		return
	}
	u.leave(w, r, p)
}
