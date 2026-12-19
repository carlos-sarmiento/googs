package contacts

import (
	"net/mail"
	"strings"
	"time"

	"google.golang.org/api/people/v1"
)

type ContactFields struct {
	Given        *string  `json:"given,omitempty"`
	Family       *string  `json:"family,omitempty"`
	Email        *string  `json:"email,omitempty"`
	Phone        *string  `json:"phone,omitempty"`
	Organization *string  `json:"org,omitempty"`
	Title        *string  `json:"title,omitempty"`
	URL          []string `json:"url,omitempty"`
	Note         *string  `json:"note,omitempty"`
	Notes        *string  `json:"notes,omitempty"`
	Address      []string `json:"address,omitempty"`
	Gender       *string  `json:"gender,omitempty"`
	Custom       []string `json:"custom,omitempty"`
	Relation     []string `json:"relation,omitempty"`
	Birthday     *string  `json:"birthday,omitempty"`
}

func (in ContactFields) any() bool {
	return in.Given != nil || in.Family != nil || in.Email != nil || in.Phone != nil || in.Organization != nil || in.Title != nil || in.URL != nil || in.Note != nil || in.Notes != nil || in.Address != nil || in.Gender != nil || in.Custom != nil || in.Relation != nil || in.Birthday != nil
}

func (in ContactFields) validate() error {
	if in.Note != nil && in.Notes != nil && *in.Note != *in.Notes {
		return invalid("note and notes conflict")
	}

	if in.Email != nil && strings.TrimSpace(*in.Email) != "" {
		v := strings.TrimSpace(*in.Email)

		a, e := mail.ParseAddress(v)
		if e != nil || a.Address != v {
			return invalid("email must be a plain email address")
		}
	}

	if in.Birthday != nil && *in.Birthday != "" {
		if _, e := time.Parse("2006-01-02", *in.Birthday); e != nil {
			return invalid("birthday must be YYYY-MM-DD")
		}
	}

	for _, values := range [][]string{in.Custom, in.Relation} {
		for _, v := range values {
			if len(values) == 1 && strings.TrimSpace(v) == "" {
				continue
			}

			key, value, ok := strings.Cut(v, "=")
			if !ok || strings.TrimSpace(key) == "" || strings.TrimSpace(value) == "" {
				return invalid("custom and relation entries must be nonempty key=value pairs")
			}
		}
	}

	return nil
}

func (in ContactFields) apply(p *people.Person) []string {
	fields := []string{}

	if in.Given != nil || in.Family != nil {
		name := &people.Name{}

		if len(p.Names) > 0 && p.Names[0] != nil {
			nameCopy := *p.Names[0]
			name = &nameCopy
		}

		if in.Given != nil {
			name.GivenName = strings.TrimSpace(*in.Given)
		}

		if in.Family != nil {
			name.FamilyName = strings.TrimSpace(*in.Family)
		}
		p.Names = []*people.Name{name}

		fields = append(fields, "names")
	}

	if in.Email != nil {
		p.EmailAddresses = []*people.EmailAddress{}
		if v := strings.TrimSpace(*in.Email); v != "" {
			p.EmailAddresses = append(p.EmailAddresses, &people.EmailAddress{Value: v})
		}

		fields = append(fields, "emailAddresses")
	}

	if in.Phone != nil {
		p.PhoneNumbers = []*people.PhoneNumber{}
		if v := strings.TrimSpace(*in.Phone); v != "" {
			p.PhoneNumbers = append(p.PhoneNumbers, &people.PhoneNumber{Value: v})
		}

		fields = append(fields, "phoneNumbers")
	}

	if in.Organization != nil || in.Title != nil {
		organization := &people.Organization{}

		if len(p.Organizations) > 0 && p.Organizations[0] != nil {
			organizationCopy := *p.Organizations[0]
			organization = &organizationCopy
		}

		if in.Organization != nil {
			organization.Name = strings.TrimSpace(*in.Organization)
		}

		if in.Title != nil {
			organization.Title = strings.TrimSpace(*in.Title)
		}

		if len(p.Organizations) == 0 {
			p.Organizations = []*people.Organization{organization}
		} else {
			p.Organizations = append([]*people.Organization{}, p.Organizations...)
			p.Organizations[0] = organization
		}

		fields = append(fields, "organizations")
	}

	if in.URL != nil {
		p.Urls = []*people.Url{}

		for _, v := range in.URL {
			if v = strings.TrimSpace(v); v != "" {
				p.Urls = append(p.Urls, &people.Url{Value: v})
			}
		}

		fields = append(fields, "urls")
	}

	note := in.Note
	if in.Notes != nil {
		note = in.Notes
	}

	if note != nil {
		p.Biographies = []*people.Biography{}
		if *note != "" {
			p.Biographies = append(p.Biographies, &people.Biography{Value: *note, ContentType: "TEXT_PLAIN"})
		}

		fields = append(fields, "biographies")
	}

	if in.Address != nil {
		p.Addresses = []*people.Address{}

		for _, v := range in.Address {
			if v = strings.TrimSpace(v); v != "" {
				p.Addresses = append(p.Addresses, &people.Address{StreetAddress: v})
			}
		}

		fields = append(fields, "addresses")
	}

	if in.Gender != nil {
		p.Genders = []*people.Gender{}
		if v := strings.TrimSpace(*in.Gender); v != "" {
			p.Genders = append(p.Genders, &people.Gender{Value: v})
		}

		fields = append(fields, "genders")
	}

	if in.Custom != nil {
		p.UserDefined = []*people.UserDefined{}

		for _, v := range in.Custom {
			if key, value, ok := strings.Cut(v, "="); ok {
				p.UserDefined = append(p.UserDefined, &people.UserDefined{Key: strings.TrimSpace(key), Value: strings.TrimSpace(value)})
			}
		}

		fields = append(fields, "userDefined")
	}

	if in.Relation != nil {
		p.Relations = []*people.Relation{}

		for _, v := range in.Relation {
			if key, value, ok := strings.Cut(v, "="); ok {
				p.Relations = append(p.Relations, &people.Relation{Type: strings.TrimSpace(key), Person: strings.TrimSpace(value)})
			}
		}

		fields = append(fields, "relations")
	}

	if in.Birthday != nil {
		p.Birthdays = []*people.Birthday{}

		if *in.Birthday != "" {
			date, _ := time.Parse("2006-01-02", *in.Birthday)
			p.Birthdays = append(p.Birthdays, &people.Birthday{Date: &people.Date{Year: int64(date.Year()), Month: int64(date.Month()), Day: int64(date.Day())}})
		}

		fields = append(fields, "birthdays")
	}

	return fields
}
