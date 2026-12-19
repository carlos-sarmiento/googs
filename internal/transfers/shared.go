package transfers

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	ft "github.com/carlos-sarmiento/nebartva/pkg/filetransfers"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
	"github.com/carlos-sarmiento/googs/internal/transferbinding"
)

type (
	sharedDescriptor    = ft.Descriptor
	sharedAuthorization struct {
		Account string `json:"account"`
		Subject string `json:"subject"`
		Profile string `json:"profile"`
		Product string `json:"product"`
		Effect  string `json:"effect"`
	}
)

type sharedClaim struct {
	// ctx is the live claim context handed out by the shared engine. It must
	// outlive the call that opened the claim, because the provider callback
	// reads the claimed bytes later under it.
	ctx        context.Context //nolint:containedctx // claim lifetime, read later by OpenClaimedRead.
	access     core.Access
	binding    ft.OperationBinding
	finish     chan ft.ConsumeOutcome
	done       chan struct{}
	finishOnce sync.Once
	outcome    ft.ConsumeOutcome
	resultErr  error
}
type providerClaim struct {
	claim    *sharedClaim
	metadata Metadata
	expires  time.Time
}
type sharedState struct {
	store      *ft.Store
	registry   *registry.Registry
	accounts   map[string]core.Account
	profile    string
	operations map[string]ft.Operation
	mu         sync.Mutex
	claims     map[string]*sharedClaim
	providers  map[[32]byte]providerClaim
}

// record embeds Metadata, so explicitly preserve its authorization fields when
// serializing legacy state instead of promoting Metadata.MarshalJSON.
func (r record) MarshalJSON() ([]byte, error) {
	type plainMetadata Metadata

	return marshal(struct {
		plainMetadata
		Owner                               core.Principal
		Subject, Operation, Product, Effect string
		Reserved                            int64
		ExpectedSize                        *int64 `json:",omitempty"`
	}{plainMetadata(r.Metadata), r.Owner, r.Subject, r.Operation, r.Product, r.Effect, r.Reserved, r.ExpectedSize})
}

func (m Metadata) MarshalJSON() ([]byte, error) {
	if m.canonical != nil {
		return marshal(m.canonical)
	}
	type plain Metadata

	return marshal(plain(m))
}

func sharedAccess(a core.Access) ft.Access {
	return ft.Access{AgentID: a.Principal.OwnerID(), Session: a.Principal.OwnerScope(), GrantDeadline: a.ExpiresAt}
}

func sharedMetadata(d ft.Descriptor) Metadata {
	m := Metadata{canonical: &d, ID: d.TransferID, Direction: d.Direction, Status: d.Status, Filename: d.Filename, MIMEType: d.MIMEType, ExpiresAt: d.ExpiresAt, URL: d.URL}
	if d.SizeBytes != nil {
		m.Size = *d.SizeBytes
	}

	if d.SHA256 != nil {
		m.SHA256 = *d.SHA256
	}

	if d.Error != nil {
		m.Error = d.Error.Message
	}

	return m
}

func (s *Store) Shared() *ft.Store {
	if s == nil || s.shared == nil {
		return nil
	}

	return s.shared.store
}

// OpenForShared isolates the shared transport from all legacy state. In particular,
// it must never run legacy recovery or sweep: a claimed record may describe an
// uncertain provider effect, and its original evidence must remain untouched.
func OpenForShared(directory, origin string, limits Limits) (*Store, error) {
	if limits.MaxFile < 1 || limits.MaxTotal < limits.MaxFile || limits.MaxOwner < limits.MaxFile || limits.MaxOwner > limits.MaxTotal || limits.MaxActive < 1 || limits.MaxOwnerActive < 1 || limits.MaxOwnerActive > limits.MaxActive || limits.Concurrency < 1 || limits.TTL <= 0 || limits.Timeout <= 0 {
		return nil, errInvalidTransferLimits
	}

	directory, err := realDirectory(directory)
	if err != nil {
		return nil, err
	}
	// Retain the Store lifecycle and deny legacy lookups even before EnableShared.
	// This database is deliberately ephemeral and never opens transfers.db.
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	db.SetMaxOpenConns(1)

	if _, err := db.ExecContext(context.Background(), `CREATE TABLE transfers(id TEXT PRIMARY KEY,record BLOB NOT NULL);
 CREATE TABLE provider_tokens(digest TEXT PRIMARY KEY,transfer_id TEXT NOT NULL,expires INTEGER NOT NULL);
 CREATE TABLE chunks(id TEXT NOT NULL,idx INTEGER NOT NULL,size INTEGER NOT NULL,digest TEXT NOT NULL,PRIMARY KEY(id,idx));`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())

	return &Store{db: db, dir: directory, publicURL: strings.TrimRight(origin, "/"), limits: limits, now: time.Now, ctx: ctx, cancel: cancel, workers: make(chan struct{}, limits.Concurrency), ingest: make(chan struct{}, 2)}, nil
}

// EnableShared is called before serving. Legacy IDs are never imported into the
// separate shared-v1 namespace, regardless of their status or expiration.
func (s *Store) EnableShared(reg *registry.Registry, accounts map[string]core.Account, profile, serviceID string) error {
	if s.shared != nil {
		return errSharedTransfersAlreadyInitialized
	}

	engine, err := ft.NewStore(ft.StoreOptions{Directory: filepath.Join(s.dir, "shared-v1"), Origin: s.publicURL, ServiceID: serviceID, Limits: ft.StoreLimits{MaxFileBytes: s.limits.MaxFile, MaxReservedBytes: s.limits.MaxTotal, MaxSessionBytes: s.limits.MaxOwner, MaxHandles: s.limits.MaxActive, MaxSessionHandles: s.limits.MaxOwnerActive}})
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	state := &sharedState{store: engine, registry: reg, accounts: accounts, profile: profile, operations: map[string]ft.Operation{}, claims: map[string]*sharedClaim{}, providers: map[[32]byte]providerClaim{}}
	for _, d := range reg.List() {
		if !d.AcceptsUpload {
			continue
		}
		desc := d

		schema, err := transferbinding.PreparationSchema(desc)
		if err != nil {
			_ = engine.Close()
			return fmt.Errorf("%w", err)
		}
		id := "googs.upload." + desc.ID
		state.operations[id] = ft.Operation{ID: id, Upload: true, MaxFileBytes: s.limits.MaxFile, ContextSchema: schema, Resolve: func(ctx context.Context, raw json.RawMessage) (ft.OperationBinding, error) {
			if err := transferbinding.ValidatePreparationContext(desc, raw); err != nil {
				return ft.OperationBinding{}, fmt.Errorf("%w", err)
			}

			var value transferbinding.Context
			if err := strictjson.Decode(raw, &value); err != nil {
				return ft.OperationBinding{}, fmt.Errorf("%w", err)
			}
			alias, _ := value.Arguments["account"].(string)

			account, ok := accounts[alias]
			if !ok {
				return ft.OperationBinding{}, errUnknownAccountAlias
			}

			product, effect := desc.Product, desc.Effect
			if desc.Resolve != nil {
				arguments, err := json.Marshal(value.Arguments)
				if err != nil {
					return ft.OperationBinding{}, fmt.Errorf("%w", err)
				}

				product, effect, err = desc.Resolve(arguments)
				if err != nil {
					return ft.OperationBinding{}, fmt.Errorf("%w", err)
				}
			}
			auth, _ := json.Marshal(sharedAuthorization{alias, account.Subject, profile, product, effect})

			return ft.OperationBinding{Operation: id, Context: raw, Authorization: auth, MaxFileBytes: s.limits.MaxFile}, nil
		}}
	}
	s.shared = state

	return nil
}

func (s *Store) SharedRegistration(authorize ft.MCPAuthorizer, product string, readonly bool) *ft.Registration {
	if s.shared == nil {
		return nil
	}
	ops := map[string]ft.Operation{}

	for id, op := range s.shared.operations {
		desc, _ := s.shared.registry.Operation(strings.TrimPrefix(id, "googs.upload."))
		if product == "" || desc.Product == product {
			ops[id] = op
		}
	}

	access := "read_write"
	if readonly {
		access = "read"
	}

	return &ft.Registration{Store: s.shared.store, Operations: ops, Authorize: authorize, Access: access, Upload: !readonly && len(ops) > 0, Download: true}
}

func (s *Store) SharedRequirement(binding *ft.OperationBinding) (core.Account, string, string, error) {
	if binding == nil {
		return core.Account{}, "", "", nil
	}

	var auth sharedAuthorization
	if strictjson.Decode(binding.Authorization, &auth) != nil || auth.Profile != s.shared.profile {
		return core.Account{}, "", "", errInvalidTransferAuthorization
	}

	account, ok := s.shared.accounts[auth.Account]
	if !ok || account.Subject != auth.Subject {
		return core.Account{}, "", "", errTransferAccountUnavailable
	}

	return account, auth.Product, auth.Effect, nil
}

func (s *Store) checkSharedAccount(id string, a core.Access) error {
	binding, err := s.shared.store.RequestBinding(sharedAccess(a), id)
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	account, _, _, err := s.SharedRequirement(&binding)
	if err != nil {
		return err
	}

	if account.Subject != a.Account.Subject || a.Profile != s.shared.profile {
		return notFound()
	}

	return nil
}

func (s *Store) consumerBinding(ctx context.Context, id string, a core.Access, operation string) (ft.OperationBinding, error) {
	if a.TransferOperation == "" || len(a.TransferArguments) == 0 {
		return ft.OperationBinding{}, errVerifiedDomainTransferArgumentsRequired
	}

	desc, ok := s.shared.registry.Operation(a.TransferOperation)
	if !ok || !desc.AcceptsUpload {
		return ft.OperationBinding{}, errUnknownUploadConsumer
	}

	if raw, ok := a.TransferEmbedded[id]; ok {
		var embedded transferbinding.Context
		if err := strictjson.Decode(raw, &embedded); err != nil {
			return ft.OperationBinding{}, fmt.Errorf("%w", err)
		}

		if embedded.Arguments["account"] != a.Account.Alias {
			return ft.OperationBinding{}, errEmbeddedAccountMismatch
		}
		op := s.shared.operations["googs.upload."+desc.ID]

		return wrapBinding(op.Resolve(ctx, raw))
	}
	// Helper-internal operation labels may differ from a registered consumer, but
	// preparation is always bound to the original authenticated native operation.
	if _, ok := s.shared.registry.Operation(operation); !ok {
		return ft.OperationBinding{}, errUnknownDestinationOperation
	}
	var args any
	decoder := json.NewDecoder(strings.NewReader(string(a.TransferArguments)))
	decoder.UseNumber()

	if err := decoder.Decode(&args); err != nil {
		return ft.OperationBinding{}, fmt.Errorf("%w", err)
	}

	templates, err := transferbinding.Slots(desc)
	if err != nil {
		return ft.OperationBinding{}, fmt.Errorf("%w", err)
	}
	slot := ""
	matches := 0
	var locate func(any, []string, string)

	locate = func(node any, tokens []string, path string) {
		if len(tokens) == 0 {
			return
		}
		visit := func(value any, part string) {
			p := path + "/" + part
			if len(tokens) > 1 {
				locate(value, tokens[1:], p)
			} else if value == id {
				slot = p
				matches++
			}
		}

		if tokens[0] == "*" {
			if values, ok := node.([]any); ok {
				for i, v := range values {
					visit(v, fmt.Sprint(i))
				}
			}

			return
		}

		if object, ok := node.(map[string]any); ok {
			if value, present := object[tokens[0]]; present {
				visit(value, tokens[0])
			}
		}
	}
	for _, template := range templates {
		locate(args, strings.Split(strings.TrimPrefix(template, "/"), "/"), "")
	}

	if matches != 1 {
		return ft.OperationBinding{}, errTransferMustOccurInExactlyOne
	}

	root, _ := args.(map[string]any)
	if root["account"] != a.Account.Alias {
		return ft.OperationBinding{}, errUploadAccountDoesNotMatchVerified
	}

	raw, err := transferbinding.UploadContext(desc, a.TransferArguments, slot)
	if err != nil {
		return ft.OperationBinding{}, fmt.Errorf("%w", err)
	}
	op := s.shared.operations["googs.upload."+desc.ID]

	return wrapBinding(op.Resolve(ctx, raw))
}

func (s *Store) sharedOpenUpload(ctx context.Context, id string, a core.Access, operation string) (io.ReadSeekCloser, Metadata, error) {
	b, err := s.consumerBinding(ctx, id, a, operation)
	if err != nil {
		return nil, Metadata{}, err
	}

	metadata, err := s.shared.store.Status(sharedAccess(a), id)
	if err != nil {
		return nil, Metadata{}, fmt.Errorf("%w", err)
	}

	claim := &sharedClaim{access: a, binding: b, finish: make(chan ft.ConsumeOutcome, 1), done: make(chan struct{})}
	type admitted struct {
		reader io.ReadSeekCloser
		err    error
	}
	ready := make(chan admitted, 1)

	go func() {
		_, err := s.shared.store.ConsumeUpload(ctx, sharedAccess(a), id, b, func(live context.Context, _ io.Reader) (ft.ConsumeOutcome, error) {
			claim.ctx = live

			reader, err := s.shared.store.OpenClaimedRead(live)
			if err != nil {
				ready <- admitted{err: err}
				return ft.ConsumeBeforeEffectFailure, fmt.Errorf("%w", err)
			}

			s.shared.mu.Lock()
			s.shared.claims[id] = claim
			s.shared.mu.Unlock()

			ready <- admitted{reader: reader}

			select {
			case result := <-claim.finish:
				return result, nil
			case <-live.Done():
				return ft.ConsumeUncertain, live.Err()
			}
		})
		s.shared.mu.Lock()
		if s.shared.claims[id] == claim {
			delete(s.shared.claims, id)
		}
		s.shared.mu.Unlock()
		claim.resultErr = err
		close(claim.done)
	}()

	select {
	case result := <-ready:
		return result.reader, sharedMetadata(metadata), result.err
	case <-claim.done:
		err := claim.resultErr
		if err == nil {
			err = errUploadAlreadyConsumed
		}

		return nil, Metadata{}, err
	case <-ctx.Done():
		return nil, Metadata{}, fmt.Errorf("%w", ctx.Err())
	}
}

func (s *Store) sharedFinishUpload(ctx context.Context, id string, a core.Access, success, noEffect bool) error {
	s.shared.mu.Lock()
	claim := s.shared.claims[id]
	s.shared.mu.Unlock()

	if claim == nil {
		if !success && !noEffect {
			return errUploadClaimNotActive
		}

		binding, err := s.consumerBinding(ctx, id, a, a.TransferOperation)
		if err != nil {
			return err
		}

		outcome := ft.ConsumeBeforeEffectFailure
		if success {
			outcome = ft.ConsumeSucceeded
		}

		if _, err = s.shared.store.ReconcileUpload(sharedAccess(a), id, binding, outcome); err != nil {
			return fmt.Errorf("%w", err)
		}

		return nil
	}

	if claim.access.Principal != a.Principal || claim.access.Account.Subject != a.Account.Subject {
		return errUploadClaimNotOwned
	}

	outcome := ft.ConsumeUncertain
	if success {
		outcome = ft.ConsumeSucceeded
	} else if noEffect {
		outcome = ft.ConsumeBeforeEffectFailure
	}

	binding, err := s.consumerBinding(ctx, id, a, a.TransferOperation)
	if err != nil {
		return err
	}

	if binding.Operation != claim.binding.Operation || !sameCanonicalJSON(binding.Context, claim.binding.Context) || !sameCanonicalJSON(binding.Authorization, claim.binding.Authorization) {
		return errUploadFinishBindingDoesNotMatch
	}

	claim.finishOnce.Do(func() {
		claim.outcome = outcome
		select {
		case claim.finish <- outcome:
		case <-claim.ctx.Done():
		}
	})

	if claim.outcome != outcome {
		return errUploadFinishOutcomeConflictsWithExisting
	}
	// Completion broadcasts its durable result to every concurrent caller.
	<-claim.done

	return claim.resultErr
}

func sameCanonicalJSON(a, b json.RawMessage) bool {
	var left, right any
	decoder := json.NewDecoder(bytes.NewReader(a))
	decoder.UseNumber()

	if decoder.Decode(&left) != nil {
		return false
	}
	decoder = json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()

	if decoder.Decode(&right) != nil {
		return false
	}

	first, err := json.Marshal(left)
	if err != nil {
		return false
	}
	second, err := json.Marshal(right)

	return err == nil && bytes.Equal(first, second)
}

func (s *Store) sharedDownload(ctx context.Context, a core.Access, op, product, name, mime string, expected, bound *int64, fetch func(context.Context) (io.ReadCloser, error)) (Metadata, error) {
	if a.TransferOperation == "" || len(a.TransferArguments) == 0 {
		return Metadata{}, errVerifiedDownloadArgumentsRequired
	}

	desc, ok := s.shared.registry.Operation(a.TransferOperation)
	if !ok || desc.Product != product {
		return Metadata{}, errDownloadOperationMismatch
	}

	effect := desc.Effect
	if desc.Resolve != nil {
		resolvedProduct, resolvedEffect, err := desc.Resolve(a.TransferArguments)
		if err != nil || resolvedProduct != product {
			return Metadata{}, errDownloadAuthorizationMismatch
		}
		effect = resolvedEffect
	}
	auth, _ := json.Marshal(sharedAuthorization{a.Account.Alias, a.Account.Subject, a.Profile, product, effect})

	raw, err := json.Marshal(map[string]any{"arguments": json.RawMessage(a.TransferArguments), "representation": op})
	if err != nil {
		return Metadata{}, fmt.Errorf("%w", err)
	}

	// The shared store reserves the binding's maximum against the session
	// and global byte limits while the producer runs, and preparations run
	// concurrently, so the reservation is the known size or the operation's
	// own bound, never the store-wide file limit when a smaller one applies.

	maximum := s.limits.MaxFile
	if expected != nil {
		if *expected < 0 || *expected > maximum {
			return Metadata{}, errInvalidDownloadSize
		}
		maximum = *expected
	} else if bound != nil {
		if *bound < 0 {
			return Metadata{}, errInvalidDownloadBound
		}
		maximum = min(maximum, *bound)
	}
	b := ft.OperationBinding{Operation: "googs.download." + desc.ID, Context: raw, Authorization: auth, MaxFileBytes: maximum}

	d, err := s.shared.store.PrepareDownload(ctx, sharedAccess(a), b, name, mime, func(ctx context.Context) (io.ReadCloser, error) {
		r, fetchErr := fetch(ctx)
		if fetchErr != nil {
			return r, fetchErr
		}

		if expected != nil {
			return &exactReadCloser{ReadCloser: r, remaining: *expected}, nil
		}

		return r, nil
	})

	return sharedMetadata(d), err
}

type exactReadCloser struct {
	io.ReadCloser
	remaining int64
}

func (r *exactReadCloser) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)

	r.remaining -= int64(n)
	if r.remaining < 0 {
		return n, errProviderDownloadExceedsDeclaredSize
	}

	if err == io.EOF && r.remaining != 0 {
		return n, io.ErrUnexpectedEOF
	}

	return n, err //nolint:wrapcheck // io.Reader contract: io.EOF must be returned unwrapped.
}

func (s *Store) sharedProviderURL(ctx context.Context, id string, a core.Access, operation string) (string, func(), error) {
	m, err := s.Status(ctx, id, a)
	if err != nil {
		return "", nil, err
	}

	if !strings.HasPrefix(m.MIMEType, "image/") {
		return "", nil, errProviderCallbackRequiresImage
	}

	reader, _, err := s.sharedOpenUpload(ctx, id, a, operation)
	if err != nil {
		return "", nil, err
	}

	_ = reader.Close()

	s.shared.mu.Lock()
	claim := s.shared.claims[id]
	s.shared.mu.Unlock()

	if claim == nil {
		return "", nil, errProviderClaimUnavailable
	}

	expiry := s.now().Add(5 * time.Minute)
	if time.Unix(m.ExpiresAt, 0).Before(expiry) {
		expiry = time.Unix(m.ExpiresAt, 0)
	}

	if !a.ExpiresAt.IsZero() && a.ExpiresAt.Before(expiry) {
		expiry = a.ExpiresAt
	}

	var secret [32]byte
	if _, err = rand.Read(secret[:]); err != nil {
		_ = s.sharedFinishUpload(ctx, id, a, false, true)
		return "", nil, fmt.Errorf("%w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	key := sha256.Sum256([]byte(token))

	s.shared.mu.Lock()
	s.shared.providers[key] = providerClaim{claim, m, expiry}
	s.shared.mu.Unlock()
	revoke := func() { s.shared.mu.Lock(); delete(s.shared.providers, key); s.shared.mu.Unlock() }

	return s.publicURL + "/mcp/transfers/provider/" + token, revoke, nil
}

func (s *Store) sharedOpenProvider(token string) (io.ReadSeekCloser, Metadata, error) {
	if len(token) != 43 {
		return nil, Metadata{}, notFound()
	}
	key := sha256.Sum256([]byte(token))

	s.shared.mu.Lock()

	item, ok := s.shared.providers[key]
	if !ok || !item.expires.After(s.now()) {
		delete(s.shared.providers, key)
		s.shared.mu.Unlock()

		return nil, Metadata{}, notFound()
	}
	s.shared.mu.Unlock()
	// The unauthenticated provider fetch reads under the claim's context,
	// which ends when the claim finishes, not under its own request.
	reader, err := s.shared.store.OpenClaimedRead(item.claim.ctx)
	if err != nil {
		return nil, Metadata{}, fmt.Errorf("%w", err)
	}

	return reader, item.metadata, nil
}

func marshal(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	return b, nil
}

func wrapBinding(b ft.OperationBinding, err error) (ft.OperationBinding, error) {
	if err != nil {
		return b, fmt.Errorf("%w", err)
	}

	return b, nil
}
