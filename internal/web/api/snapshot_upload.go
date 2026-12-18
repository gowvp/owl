package api

import (
	"bytes"
	"image/jpeg"
	"io"
	"net/http"
	"os"

	"github.com/gin-gonic/gin"
	"github.com/ixugo/goddd/pkg/reason"
	"github.com/ixugo/goddd/pkg/web"
)

func uploadSnapshot(c *gin.Context) {
	const maxSize = 10 << 20
	b, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxSize))
	if _, ok := err.(*http.MaxBytesError); ok {
		web.Fail(c, reason.ErrFileTooLarge.WithHTTPStatus(http.StatusRequestEntityTooLarge))
		return
	}
	if err != nil {
		web.Fail(c, reason.ErrBadRequest.WithMsg("读取快照失败"))
		return
	}
	if _, err := jpeg.DecodeConfig(bytes.NewReader(b)); err != nil {
		web.Fail(c, reason.ErrBadRequest.WithMsg("需要 JPEG 快照"))
		return
	}
	if err := saveSnapshot(b); err != nil {
		web.Fail(c, reason.ErrServer.WithHTTPStatus(http.StatusInternalServerError).WithMsg("保存快照失败"))
		return
	}
	web.Success(c, web.ResponseMsg{Msg: "ok"})
}

func saveSnapshot(b []byte) error {
	f, err := os.CreateTemp(".", "snapshot-*.jpg")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
