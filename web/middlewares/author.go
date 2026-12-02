package middlewares

import "github.com/labstack/echo/v4"

const contextRequestAuthor = "request_author"

// Author is the member of a shared drive behind a request that reaches the
// instance of the owner of the drive.
type Author struct {
	Instance string
	Email    string
}

// SetAuthor stores the member who makes the request.
func SetAuthor(c echo.Context, author *Author) {
	c.Set(contextRequestAuthor, author)
}

// GetAuthor returns the member who makes the request, when it is one.
func GetAuthor(c echo.Context) (*Author, bool) {
	author, ok := c.Get(contextRequestAuthor).(*Author)
	return author, ok && author != nil
}
