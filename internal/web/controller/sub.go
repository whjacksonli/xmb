package controller

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

type SubController struct {
	subService service.SubService
}

func NewSubController() *SubController {
	return &SubController{}
}

func (a *SubController) HandleSub(c *gin.Context) {
	subID := c.Param("subId")
	res, err := a.subService.Resolve(subID, c.Request.Host)
	if err != nil {
		if service.IsSubNotFound(err) {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}

	c.Header("Subscription-Userinfo", res.UserInfo)
	c.Header("Profile-Update-Interval", "12")
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(res.Body))
}
