package gmail

import (
	"context"
	"errors"
	"fmt"
	htmlpkg "html"
	"io"
	"net/url"
	"strings"

	"golang.org/x/net/html"
	api "google.golang.org/api/gmail/v1"
	gapi "google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/mailmime"
)

func (s *Service) quoteInlineImages(ctx context.Context, c *api.Service, message *api.Message, body, policy string) (string, []mailmime.Attachment, error) {
	parts := map[string]*api.MessagePart{}
	var visit func(*api.MessagePart)
	visit = func(p *api.MessagePart) {
		if p == nil {
			return
		}

		cid := strings.TrimSpace(strings.Trim(header(p, "Content-ID"), "<>"))
		if cid != "" {
			parts[cid] = p
		}

		for _, child := range p.Parts {
			visit(child)
		}
	}
	visit(message.Payload)
	loaded := map[string]bool{}
	missing := map[string]bool{}
	var attached []mailmime.Attachment
	var total int64
	var out strings.Builder

	tokens := html.NewTokenizer(strings.NewReader(body))
	for {
		kind := tokens.Next()
		if kind == html.ErrorToken {
			if !errors.Is(tokens.Err(), io.EOF) {
				return "", nil, wrapErr(tokens.Err())
			}

			break
		}

		raw := string(tokens.Raw())
		if kind == html.StartTagToken || kind == html.SelfClosingTagToken {
			token := tokens.Token()
			if token.Data == "img" {
				cid := ""

				for _, attr := range token.Attr {
					if attr.Key == "src" && strings.HasPrefix(strings.ToLower(attr.Val), "cid:") {
						cid = attr.Val[4:]
						if decoded, e := url.PathUnescape(cid); e == nil {
							cid = decoded
						}
					}
				}

				if cid != "" {
					if !loaded[cid] && !missing[cid] {
						part := parts[cid]
						if part == nil || part.Body == nil {
							missing[cid] = true
						} else {
							b := part.Body
							if b.AttachmentId != "" {
								var e error

								b, e = c.Users.Messages.Attachments.Get("me", message.Id, b.AttachmentId).Context(ctx).Do()
								if e != nil {
									var ge *gapi.Error
									if errors.As(e, &ge) && ge.Code == 404 {
										missing[cid] = true
									} else {
										return "", nil, fmt.Errorf("%w", e)
									}
								}
							}

							if !missing[cid] {
								data, e := decode(b.Data)
								if e != nil {
									return "", nil, e
								}

								if int64(len(data)) != b.Size {
									return "", nil, invalid("quoted inline image size mismatch")
								}

								total += int64(len(data))
								if total > 18<<20 {
									return "", nil, invalid("quoted inline images exceed 18 MiB")
								}

								name := part.Filename
								if name == "" {
									name = "inline"
								}
								attached = append(attached, mailmime.Attachment{Filename: name, MIMEType: part.MimeType, Data: data, DataSet: true, Inline: true, ContentID: cid})
								loaded[cid] = true
							}
						}
					}

					if missing[cid] {
						if policy != "placeholder" {
							return "", nil, invalid("quoted inline image is missing; use a draft placeholder policy or no_quote")
						}
						raw = "<span>[Missing inline image: " + htmlpkg.EscapeString(cid) + "]</span>"
					}
				}
			}
		}

		out.WriteString(raw)
	}

	return out.String(), attached, nil
}
