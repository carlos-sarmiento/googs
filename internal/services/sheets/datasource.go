package sheets

import (
	"context"
	"strings"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
)

const bigQueryReadonlyScope = "https://www.googleapis.com/auth/bigquery.readonly"

func (s *Service) checkDataSource(ctx context.Context, a core.Access, spreadsheet string, r *api.Request) error {
	if _, e := s.Accounts.Client(a.Account, api.SpreadsheetsScope, bigQueryReadonlyScope); e != nil {
		return wrapErr(e)
	}

	if r.AddDataSource != nil {
		d := r.AddDataSource.DataSource
		if d == nil || d.Spec == nil || d.Spec.BigQuery == nil {
			return invalid("a BigQuery data-source spec is required")
		}

		b := d.Spec.BigQuery
		if b.ProjectId == "" || (b.QuerySpec == nil) == (b.TableSpec == nil) {
			return invalid("billing project and exactly one query/table spec are required")
		}

		if b.QuerySpec != nil && strings.TrimSpace(b.QuerySpec.RawQuery) == "" {
			return invalid("query cannot be empty")
		}

		if b.TableSpec != nil && (b.TableSpec.DatasetId == "" || b.TableSpec.TableId == "") {
			return invalid("table spec requires datasetId and tableId")
		}
	}

	if r.UpdateDataSource != nil {
		u := r.UpdateDataSource

		d := u.DataSource
		if d == nil || d.DataSourceId == "" || d.Spec == nil || d.Spec.BigQuery == nil || u.Fields == "" {
			return invalid("data source ID, partial BigQuery spec and field mask are required")
		}

		b := d.Spec.BigQuery
		if b.QuerySpec != nil && b.TableSpec != nil {
			return invalid("query and table fields are mutually exclusive")
		}

		c, e := s.client(ctx, a.Account, true, bigQueryReadonlyScope)
		if e != nil {
			return e
		}

		book, e := c.Spreadsheets.Get(spreadsheet).Fields("dataSources").Context(ctx).Do()
		if e != nil {
			return wrapErr(e)
		}
		var existing *api.DataSource

		for _, source := range book.DataSources {
			if source != nil && source.DataSourceId == d.DataSourceId {
				existing = source
				break
			}
		}

		if existing == nil {
			return core.E("not_found", 404, "data source not found")
		}

		if existing.Spec == nil || existing.Spec.BigQuery == nil {
			return invalid("existing source is not BigQuery")
		}

		if b.QuerySpec != nil && existing.Spec.BigQuery.QuerySpec == nil {
			return invalid("cannot update query fields on a table source")
		}

		if b.TableSpec != nil && existing.Spec.BigQuery.TableSpec == nil {
			return invalid("cannot update table fields on a query source")
		}
	}

	if r.DeleteDataSource != nil && r.DeleteDataSource.DataSourceId == "" {
		return invalid("data source ID is required")
	}

	if r.RefreshDataSource != nil && r.RefreshDataSource.DataSourceId == "" && r.RefreshDataSource.References == nil && !r.RefreshDataSource.IsAll {
		return invalid("refresh requires a data source ID or explicit references")
	}

	return nil
}

func checkDataSourceReplies(requests []*api.Request, response *api.BatchUpdateSpreadsheetResponse) error {
	for i, request := range requests {
		if request.AddDataSource == nil && request.UpdateDataSource == nil && request.RefreshDataSource == nil {
			continue
		}

		sourceID := ""
		if request.UpdateDataSource != nil && request.UpdateDataSource.DataSource != nil {
			sourceID = request.UpdateDataSource.DataSource.DataSourceId
		}

		if request.RefreshDataSource != nil {
			sourceID = request.RefreshDataSource.DataSourceId
		}

		partial := func(message string) error {
			return core.E("partial_failure", 502, "Google accepted the spreadsheet mutation for data source "+sourceID+" but "+message+"; inspect the data source before retrying")
		}
		if response == nil || i >= len(response.Replies) || response.Replies[i] == nil {
			return partial("omitted the data-source execution reply")
		}
		reply := response.Replies[i]
		var status *api.DataExecutionStatus

		switch {
		case request.AddDataSource != nil:
			if reply.AddDataSource == nil || reply.AddDataSource.DataSource == nil || reply.AddDataSource.DataSource.DataSourceId == "" {
				return partial("omitted the created data source")
			}
			sourceID = reply.AddDataSource.DataSource.DataSourceId
			status = reply.AddDataSource.DataExecutionStatus
		case request.UpdateDataSource != nil:
			if reply.UpdateDataSource == nil {
				return partial("omitted the updated data-source reply")
			}

			if reply.UpdateDataSource.DataSource != nil && reply.UpdateDataSource.DataSource.DataSourceId != "" && reply.UpdateDataSource.DataSource.DataSourceId != sourceID {
				return partial("returned a different data source ID")
			}
			status = reply.UpdateDataSource.DataExecutionStatus
		case request.RefreshDataSource != nil:
			if reply.RefreshDataSource == nil {
				return partial("omitted the refresh execution reply")
			}

			for _, s := range reply.RefreshDataSource.Statuses {
				if s != nil && s.DataExecutionStatus != nil && s.DataExecutionStatus.State == "FAILED" {
					return partial("data-source refresh execution failed")
				}
			}
		}

		if status != nil && status.State == "FAILED" {
			return partial("data-source execution failed")
		}
	}

	return nil
}
