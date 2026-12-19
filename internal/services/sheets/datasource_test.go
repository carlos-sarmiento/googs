package sheets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestDataSourceNativeSpecsPartialMasksAndExecutionFailures(t *testing.T) {
	var writes int
	fail := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(`{"dataSources":[{"dataSourceId":"query","spec":{"bigQuery":{"projectId":"payer","querySpec":{"rawQuery":"SELECT 1"}}}},{"dataSourceId":"table","spec":{"bigQuery":{"projectId":"payer","tableSpec":{"tableProjectId":"owner","datasetId":"dataset","tableId":"existing"}}}}]}`))
			return
		}

		writes++
		var b api.BatchUpdateSpreadsheetRequest
		json.NewDecoder(r.Body).Decode(&b)

		req := b.Requests[0]
		switch {
		case req.AddDataSource != nil:
			spec := req.AddDataSource.DataSource.Spec.BigQuery
			if spec.ProjectId != "payer" {
				t.Error(spec)
			}

			if spec.TableSpec != nil && (spec.TableSpec.TableProjectId != "owner" || spec.TableSpec.DatasetId != "dataset" || spec.TableSpec.TableId != "table") {
				t.Error(spec)
			}

			state := "SUCCEEDED"
			if fail {
				state = "FAILED"
			}

			w.Write([]byte(`{"replies":[{"addDataSource":{"dataSource":{"dataSourceId":"created-source"},"dataExecutionStatus":{"state":"` + state + `"}}}]}`))
		case req.UpdateDataSource != nil:
			if req.UpdateDataSource.Fields != "spec.bigQuery.projectId" || req.UpdateDataSource.DataSource.Spec.BigQuery.ProjectId != "next-payer" || req.UpdateDataSource.DataSource.Spec.BigQuery.TableSpec != nil {
				t.Error("partial update overwrote table fields", req.UpdateDataSource)
			}

			w.Write([]byte(`{"replies":[{"updateDataSource":{"dataSource":{"dataSourceId":"table"},"dataExecutionStatus":{"state":"RUNNING"}}}]}`))
		case req.RefreshDataSource != nil:
			if req.RefreshDataSource.DataSourceId != "table" || !req.RefreshDataSource.Force {
				t.Error(req.RefreshDataSource)
			}

			state := "RUNNING"
			if fail {
				state = "FAILED"
			}

			w.Write([]byte(`{"replies":[{"refreshDataSource":{"statuses":[{"dataExecutionStatus":{"state":"` + state + `"}}]}}]}`))
		case req.DeleteDataSource != nil:
			if req.DeleteDataSource.DataSourceId != "table" {
				t.Error(req.DeleteDataSource)
			}

			w.Write([]byte(`{"replies":[{}]}`))
		}
	}))
	defer srv.Close()
	p := &provider{client: srv.Client()}
	s := Service{Accounts: p, Endpoint: srv.URL + "/"}
	reg := registry.New()
	s.Register(reg)

	invoke := func(name, request string) error {
		op, _ := reg.Get(name)
		_, e := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","spreadsheet_id":"book","request":`+request+`}`))

		return wrapErr(e)
	}
	for _, tc := range []struct{ name, request string }{
		{"sheets_datasource_add", `{"dataSource":{"spec":{"bigQuery":{"projectId":"payer","querySpec":{"rawQuery":"SELECT 1"}}}}}`},
		{"sheets_datasource_add", `{"dataSource":{"spec":{"bigQuery":{"projectId":"payer","tableSpec":{"tableProjectId":"owner","datasetId":"dataset","tableId":"table"}}}}}`},
		{"sheets_datasource_update", `{"dataSource":{"dataSourceId":"table","spec":{"bigQuery":{"projectId":"next-payer"}}},"fields":"spec.bigQuery.projectId"}`},
		{"sheets_datasource_refresh", `{"dataSourceId":"table","force":true}`},
		{"sheets_datasource_delete", `{"dataSourceId":"table"}`},
	} {
		if e := invoke(tc.name, tc.request); e != nil {
			t.Fatal(tc.name, e)
		}
	}

	if writes != 5 || !strings.Contains(strings.Join(p.scopes, " "), bigQueryReadonlyScope) {
		t.Fatal(writes, p.scopes)
	}

	if e := invoke("sheets_datasource_update", `{"dataSource":{"dataSourceId":"table","spec":{"bigQuery":{"querySpec":{"rawQuery":"SELECT 2"}}}},"fields":"spec.bigQuery.querySpec.rawQuery"}`); e == nil || writes != 5 {
		t.Fatal("query/table mismatch mutated provider", e, writes)
	}
	fail = true

	if e := invoke("sheets_datasource_add", `{"dataSource":{"spec":{"bigQuery":{"projectId":"payer","querySpec":{"rawQuery":"SELECT 1"}}}}}`); e == nil || !strings.Contains(e.Error(), "created-source") {
		t.Fatal("failed execution lost source ID", e)
	}

	if e := invoke("sheets_datasource_refresh", `{"dataSourceId":"table","force":true}`); e == nil {
		t.Fatal("failed refresh reported success")
	}
}

func TestDataSourceTableReadBoundsAndSyncAllFallback(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(map[bool]string{false: "explicit-columns", true: "sync-all"}[fallback], func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if strings.Contains(r.URL.Path, "/values/") {
					if !strings.Contains(r.URL.Path, "Tab!C2:D4") || r.URL.Query().Get("valueRenderOption") != "UNFORMATTED_VALUE" {
						t.Error(r.URL.String())
					}

					w.Write([]byte(`{"range":"Tab!C2:D4","values":[["head1","head2"],[1,2],[3,4]]}`))

					return
				}

				if strings.Contains(r.URL.Query().Get("fields"), "dataSourceSheetProperties") {
					w.Write([]byte(`{"sheets":[{"properties":{"dataSourceSheetProperties":{"dataSourceId":"source","columns":[{"name":"a"},{"name":"b"}]}}}]}`))
					return
				}

				columns := `,"columns":[{"reference":{"name":"a"}},{"reference":{"name":"b"}}]`
				if fallback {
					columns = ""
				}

				w.Write([]byte(`{"sheets":[{"properties":{"sheetId":2,"title":"Tab"},"data":[{"startRow":1,"startColumn":2,"rowData":[{"values":[{"dataSourceTable":{"dataSourceId":"source","columnSelectionType":"SYNC_ALL","rowLimit":5` + columns + `}}]}]}]}]}`))
			}))
			defer srv.Close()
			s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

			out, e := s.readDataTable(context.Background(), core.Access{}, DataTableReadInput{SpreadsheetID: "book", Anchor: "Tab!C2", MaxRows: 2, Render: "UNFORMATTED_VALUE"})
			if e != nil || !out.Truncated || out.DataSourceID != "source" || len(out.Values.Values) != 3 {
				t.Fatal(out, e)
			}
		})
	}
}

func TestMissingDataSourceReplyIsNotSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	_, e := s.Batch(context.Background(), core.Access{}, BatchInput{SpreadsheetID: "book", Requests: []*api.Request{{RefreshDataSource: &api.RefreshDataSourceRequest{DataSourceId: "source"}}}})
	if e == nil || !strings.Contains(e.Error(), "inspect the data source before retrying") {
		t.Fatal(e)
	}
}
