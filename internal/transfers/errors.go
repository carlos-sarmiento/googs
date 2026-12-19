package transfers

import "errors"

// Sentinel errors returned by this package. Their text is part of the
// observable behaviour and must not change.
var (
	errDownloadAuthorizationMismatch            = errors.New("download authorization mismatch")
	errDownloadOperationMismatch                = errors.New("download operation mismatch")
	errEmbeddedAccountMismatch                  = errors.New("embedded account mismatch")
	errInvalidDownloadBound                     = errors.New("invalid download bound")
	errInvalidDownloadSize                      = errors.New("invalid download size")
	errInvalidTransferAuthorization             = errors.New("invalid transfer authorization")
	errInvalidTransferLimits                    = errors.New("invalid transfer limits")
	errInvalidTransferRecord                    = errors.New("invalid transfer record")
	errProviderCallbackRequiresImage            = errors.New("provider callback requires image")
	errProviderClaimUnavailable                 = errors.New("provider claim unavailable")
	errProviderDownloadExceedsDeclaredSize      = errors.New("provider download exceeds declared size")
	errSharedTransfersAlreadyInitialized        = errors.New("shared transfers already initialized")
	errTransferAccountUnavailable               = errors.New("transfer account unavailable")
	errTransferMustOccurInExactlyOne            = errors.New("transfer must occur in exactly one declared input slot")
	errUnknownAccountAlias                      = errors.New("unknown account alias")
	errUnknownDestinationOperation              = errors.New("unknown destination operation")
	errUnknownUploadConsumer                    = errors.New("unknown upload consumer")
	errUploadAccountDoesNotMatchVerified        = errors.New("upload account does not match verified access")
	errUploadAlreadyConsumed                    = errors.New("upload already consumed")
	errUploadClaimNotActive                     = errors.New("upload claim not active")
	errUploadClaimNotOwned                      = errors.New("upload claim not owned")
	errUploadFinishBindingDoesNotMatch          = errors.New("upload finish binding does not match active claim")
	errUploadFinishOutcomeConflictsWithExisting = errors.New("upload finish outcome conflicts with existing decision")
	errVerifiedDomainTransferArgumentsRequired  = errors.New("verified domain transfer arguments required")
	errVerifiedDownloadArgumentsRequired        = errors.New("verified download arguments required")
)
