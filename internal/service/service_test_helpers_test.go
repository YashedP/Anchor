//nolint:wsl_v5 // Service test fakes group setup and state mutation tightly for readability.
package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/storage"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	serviceTestUserID            = "user-1"
	serviceTestDisplayName       = "Ada"
	serviceTestOnboardingEmail   = "onboarding@example.com"
	serviceTestGoalID            = "goal-1"
	serviceTestAvatarContentType = "image/jpeg"
)

var (
	errWelcomeEmailDown = errors.New("welcome email down")
	errStorageDown      = errors.New("storage down")
	errEmailDown        = errors.New("email down")
	errAlreadyGone      = errors.New("already gone")
	errMissingObject    = errors.New("missing object")
)

// fakeAccountIdentity stands in for identity's half of the account
// lifecycle. It runs nothing inside a transaction: it type-asserts the product
// hook to read and fill its fields as the real hook would.
type fakeAccountIdentity struct {
	users                     map[string]*model.User
	deleteAccountErr          error
	accountDeletion           *repository.AccountDeletion
	deletedID                 string
	completedOnboardingUserID string
	completedOnboardingName   string
}

func newFakeAccountIdentity() *fakeAccountIdentity {
	return &fakeAccountIdentity{
		users: map[string]*model.User{},
	}
}

func (a *fakeAccountIdentity) DeleteAccount(_ context.Context, userID string, product identity.TxHook) (string, error) {
	deletion, ok := product.(*repository.AccountDeletion)
	if !ok {
		return "", fmt.Errorf("%w: account deletion hook %T", errUnexpectedTxHook, product)
	}

	if a.deleteAccountErr != nil {
		return "", a.deleteAccountErr
	}

	user, ok := a.users[userID]
	if !ok {
		return "", identity.ErrUserNotFound
	}

	deletion.DisplayName = fallbackDisplayName
	if a.accountDeletion != nil {
		deletion.DisplayName = a.accountDeletion.DisplayName
		deletion.CleanupJobs = cloneObjectCleanupJobs(a.accountDeletion.CleanupJobs)
	}

	delete(a.users, userID)
	a.deletedID = userID

	return user.Email, nil
}

func (a *fakeAccountIdentity) CompleteOnboarding(_ context.Context, userID string, _ timestamp.Time, product identity.TxHook) (string, error) {
	profile, ok := product.(*repository.OnboardingProfile)
	if !ok {
		return "", fmt.Errorf("%w: onboarding hook %T", errUnexpectedTxHook, product)
	}

	a.completedOnboardingUserID = userID
	a.completedOnboardingName = profile.Name

	return serviceTestOnboardingEmail, nil
}

var errUnexpectedTxHook = errors.New("unexpected identity transaction hook")

// fallbackDisplayName is the greeting product hooks use without a profile name.
const fallbackDisplayName = "User"

type fakeProfileRepo struct {
	profiles    map[string]*model.Profile
	byUserIDErr error
	createErr   error
	updateErr   error
	lastUpdate  profileUpdateCall
}

type profileUpdateCall struct {
	userID string
	name   string
}

func newFakeProfileRepo() *fakeProfileRepo {
	return &fakeProfileRepo{profiles: map[string]*model.Profile{}}
}

func (r *fakeProfileRepo) ByUserID(_ context.Context, userID string) (*model.Profile, error) {
	if r.byUserIDErr != nil {
		return nil, r.byUserIDErr
	}

	profile, ok := r.profiles[userID]
	if !ok {
		return nil, repository.ErrProfileNotFound
	}

	return cloneProfile(profile), nil
}

func (r *fakeProfileRepo) Create(_ context.Context, profile *model.Profile) error {
	if r.createErr != nil {
		return r.createErr
	}

	r.profiles[profile.UserID] = cloneProfile(profile)

	return nil
}

func (r *fakeProfileRepo) UpdateName(_ context.Context, userID, name string) (*model.Profile, error) {
	r.lastUpdate = profileUpdateCall{userID: userID, name: name}
	if r.updateErr != nil {
		return nil, r.updateErr
	}

	profile, ok := r.profiles[userID]
	if !ok {
		return nil, repository.ErrProfileNotFound
	}

	profile.Name = name
	profile.UpdatedAt = timestamp.Now()

	return cloneProfile(profile), nil
}

type fakeEmailService struct {
	welcomeEmails   []emailNameCall
	accountDeleted  []emailNameCall
	err             error
	notificationErr error
}

type emailNameCall struct {
	email string
	name  string
}

func (s *fakeEmailService) SendWelcomeEmail(_ context.Context, email, name string) error {
	s.welcomeEmails = append(s.welcomeEmails, emailNameCall{email: email, name: name})

	return s.notificationErr
}

func (s *fakeEmailService) SendAccountDeletedEmail(_ context.Context, email, name string) error {
	s.accountDeleted = append(s.accountDeleted, emailNameCall{email: email, name: name})

	return s.err
}

type fakeSubscriptionReader struct {
	sub       *model.Subscription
	err       error
	userID    string
	readCalls int
}

func (r *fakeSubscriptionReader) Subscription(_ context.Context, userID string) (*model.Subscription, error) {
	r.userID = userID
	r.readCalls++
	if r.err != nil {
		return nil, r.err
	}

	if r.sub == nil {
		return nil, repository.ErrSubscriptionNotFound
	}

	return cloneSubscription(r.sub), nil
}

type fakeSubscriptionRepo struct {
	byIDSub                 *model.Subscription
	byUserSub               *model.Subscription
	byProviderSub           *model.Subscription
	byProviderCustomerSub   *model.Subscription
	hasBillingState         bool
	hasBillingStateErr      error
	err                     error
	recordApplied           bool
	recordErr               error
	reconcileApplied        bool
	reconcileErr            error
	applyApplied            bool
	applyErr                error
	lastByIDUserID          string
	lastByIDSubscriptionID  string
	lastProvider            model.SubscriptionProvider
	lastProviderSubID       string
	lastProviderCustomerID  string
	lastEvent               model.ProviderEvent
	lastEventSubscriptionID string
	lastReconcileRank       int
	lastApplyRank           int
	lastApplyUpdate         model.ProviderSubscriptionUpdate
}

func (r *fakeSubscriptionRepo) Create(context.Context, *model.Subscription) error {
	return nil
}

func (r *fakeSubscriptionRepo) ByID(_ context.Context, userID, subscriptionID string) (*model.Subscription, error) {
	r.lastByIDUserID = userID
	r.lastByIDSubscriptionID = subscriptionID
	if r.err != nil {
		return nil, r.err
	}

	if r.byIDSub == nil {
		return nil, repository.ErrSubscriptionNotFound
	}

	return cloneSubscription(r.byIDSub), nil
}

func (r *fakeSubscriptionRepo) ByUserID(_ context.Context, userID string) (*model.Subscription, error) {
	r.lastByIDUserID = userID
	if r.err != nil {
		return nil, r.err
	}

	if r.byUserSub == nil {
		return nil, repository.ErrSubscriptionNotFound
	}

	return cloneSubscription(r.byUserSub), nil
}

func (r *fakeSubscriptionRepo) HasBillingState(context.Context) (bool, error) {
	return r.hasBillingState, r.hasBillingStateErr
}

func (r *fakeSubscriptionRepo) ByProviderSubscriptionID(_ context.Context, provider model.SubscriptionProvider, providerSubID string) (*model.Subscription, error) {
	r.lastProvider = provider
	r.lastProviderSubID = providerSubID
	if r.err != nil {
		return nil, r.err
	}

	if r.byProviderSub == nil {
		return nil, repository.ErrSubscriptionNotFound
	}

	return cloneSubscription(r.byProviderSub), nil
}

func (r *fakeSubscriptionRepo) ByProviderCustomerID(_ context.Context, provider model.SubscriptionProvider, providerCustomerID string) (*model.Subscription, error) {
	r.lastProvider = provider
	r.lastProviderCustomerID = providerCustomerID
	if r.err != nil {
		return nil, r.err
	}

	if r.byProviderCustomerSub == nil {
		return nil, repository.ErrSubscriptionNotFound
	}

	return cloneSubscription(r.byProviderCustomerSub), nil
}

func (r *fakeSubscriptionRepo) RecordProviderEvent(_ context.Context, event model.ProviderEvent, subscriptionID string) (bool, error) {
	r.lastEvent = event
	r.lastEventSubscriptionID = subscriptionID

	return r.recordApplied, r.recordErr
}

func (r *fakeSubscriptionRepo) ReconcileProviderIdentifiers(
	_ context.Context,
	event model.ProviderEvent,
	subscriptionID string,
	rank int,
	providerCustomerID, providerSubscriptionID string,
) (bool, error) {
	r.lastEvent = event
	r.lastEventSubscriptionID = subscriptionID
	r.lastReconcileRank = rank
	r.lastProviderCustomerID = providerCustomerID
	r.lastProviderSubID = providerSubscriptionID

	return r.reconcileApplied, r.reconcileErr
}

func (r *fakeSubscriptionRepo) ApplyProviderEvent(_ context.Context, event model.ProviderEvent, subscriptionID string, rank int, update model.ProviderSubscriptionUpdate) (bool, error) {
	r.lastEvent = event
	r.lastEventSubscriptionID = subscriptionID
	r.lastApplyRank = rank
	r.lastApplyUpdate = update

	return r.applyApplied, r.applyErr
}

type fakeCheckoutReservationRepo struct{}

func (r *fakeCheckoutReservationRepo) Acquire(_ context.Context, _ string, candidate *model.CheckoutReservation) (*model.CheckoutReservation, error) {
	return candidate, nil
}

func (r *fakeCheckoutReservationRepo) Finalize(_ context.Context, reservationID, providerSessionID, checkoutURL string, now timestamp.Time) (*model.CheckoutReservation, error) {
	return &model.CheckoutReservation{
		ID:                reservationID,
		ProviderSessionID: &providerSessionID,
		CheckoutURL:       &checkoutURL,
		UpdatedAt:         now,
	}, nil
}

func (r *fakeCheckoutReservationRepo) ConfirmExpired(_ context.Context, _, _ string, _ timestamp.Time) (bool, error) {
	return true, nil
}

func (r *fakeCheckoutReservationRepo) Complete(_ context.Context, _ model.ProviderEvent, _ repository.CheckoutCompletion) (bool, error) {
	return true, nil
}

func (r *fakeCheckoutReservationRepo) Expire(_ context.Context, _ model.ProviderEvent, _ repository.CheckoutExpiration) (bool, error) {
	return true, nil
}

type fakeGoalRepo struct {
	goals                  map[string]*model.Goal
	count                  int
	err                    error
	createErr              error
	updateErr              error
	deleteErr              error
	completeErr            error
	uncompleteErr          error
	lastUserID             string
	lastGoalID             string
	lastSort               string
	lastLimit              int
	lastOffset             int
	lastCreated            *model.Goal
	lastEntryCount         int
	lastCreateLimit        int
	createConstraints      []repository.GoalCreationConstraint
	lastUpdatedUserID      string
	lastUpdatedGoalID      string
	lastUpdatedTitle       string
	lastUpdatedDescription string
	lastDeletedUserID      string
	lastDeletedGoalID      string
	lastCompletedUserID    string
	lastCompletedGoalID    string
	lastCompletedStep      int
	lastCompletedTotal     int
	lastUncompletedUserID  string
	lastUncompletedGoalID  string
	lastUncompletedStep    int
}

func newFakeGoalRepo() *fakeGoalRepo {
	return &fakeGoalRepo{goals: map[string]*model.Goal{}}
}

func (r *fakeGoalRepo) CreateWithEntriesWithinLimit(
	_ context.Context,
	goal *model.Goal,
	entryCount int,
	constraint repository.GoalCreationConstraint,
) error {
	r.lastUserID = goal.UserID
	r.lastCreateLimit = constraint.Limit
	r.createConstraints = append(r.createConstraints, constraint)
	if r.createErr != nil {
		return r.createErr
	}
	if constraint.Limit != -1 && r.count >= constraint.Limit {
		return repository.ErrGoalLimitReached
	}

	r.lastCreated = cloneGoal(goal)
	r.lastEntryCount = entryCount

	r.goals[goal.ID] = cloneGoal(goal)

	return nil
}

func (r *fakeGoalRepo) ByID(_ context.Context, userID, goalID string) (*model.Goal, error) {
	r.lastUserID = userID
	r.lastGoalID = goalID
	if r.err != nil {
		return nil, r.err
	}

	goal, ok := r.goals[goalID]
	if !ok || goal.UserID != userID {
		return nil, repository.ErrGoalNotFound
	}

	return cloneGoal(goal), nil
}

func (r *fakeGoalRepo) Goals(_ context.Context, userID, sortBy string, limit, offset int) ([]*model.Goal, error) {
	r.lastUserID = userID
	r.lastSort = sortBy
	r.lastLimit = limit
	r.lastOffset = offset
	if r.err != nil {
		return nil, r.err
	}

	var goals []*model.Goal
	for _, goal := range r.goals {
		if goal.UserID == userID {
			goals = append(goals, cloneGoal(goal))
		}
	}

	return goals, nil
}

func (r *fakeGoalRepo) UpdateMetadata(
	_ context.Context,
	userID, goalID, title, description string,
) (*model.Goal, error) {
	r.lastUpdatedUserID = userID
	r.lastUpdatedGoalID = goalID
	r.lastUpdatedTitle = title
	r.lastUpdatedDescription = description
	if r.updateErr != nil {
		return nil, r.updateErr
	}

	goal, ok := r.goals[goalID]
	if !ok || goal.UserID != userID {
		return nil, repository.ErrGoalNotFound
	}

	goal.Title = title
	goal.Description = description

	return cloneGoal(goal), nil
}

func (r *fakeGoalRepo) Delete(_ context.Context, userID, goalID string) error {
	r.lastDeletedUserID = userID
	r.lastDeletedGoalID = goalID
	if r.deleteErr != nil {
		return r.deleteErr
	}

	delete(r.goals, goalID)

	return nil
}

func (r *fakeGoalRepo) CompleteEntry(_ context.Context, userID, goalID string, step, totalSteps int) (*model.Goal, error) {
	r.lastCompletedUserID = userID
	r.lastCompletedGoalID = goalID
	r.lastCompletedStep = step
	r.lastCompletedTotal = totalSteps
	if r.completeErr != nil {
		return nil, r.completeErr
	}

	goal := &model.Goal{ID: goalID, UserID: userID, CurrentStep: step, Status: model.GoalStatusActive}
	if step == totalSteps {
		goal.Status = model.GoalStatusCompleted
	}

	return goal, nil
}

func (r *fakeGoalRepo) UncompleteEntry(_ context.Context, userID, goalID string, step int) (*model.Goal, error) {
	r.lastUncompletedUserID = userID
	r.lastUncompletedGoalID = goalID
	r.lastUncompletedStep = step
	if r.uncompleteErr != nil {
		return nil, r.uncompleteErr
	}

	return &model.Goal{ID: goalID, UserID: userID, CurrentStep: step - 1, Status: model.GoalStatusActive}, nil
}

type fakeGoalEntryRepo struct {
	entries       []*model.GoalEntry
	err           error
	updateErr     error
	lastUserID    string
	lastGoalID    string
	lastStep      int
	lastNote      string
	lastCompleted *timestamp.Time
}

func (r *fakeGoalEntryRepo) Entries(_ context.Context, userID, goalID string) ([]*model.GoalEntry, error) {
	r.lastUserID = userID
	r.lastGoalID = goalID
	if r.err != nil {
		return nil, r.err
	}

	entries := make([]*model.GoalEntry, 0, len(r.entries))
	for _, entry := range r.entries {
		if entry.GoalID == goalID {
			entries = append(entries, cloneGoalEntry(entry))
		}
	}

	return entries, nil
}

func (r *fakeGoalEntryRepo) UpdateEntry(_ context.Context, userID, goalID string, step int, note string, completedAt *timestamp.Time) error {
	r.lastUserID = userID
	r.lastGoalID = goalID
	r.lastStep = step
	r.lastNote = note
	r.lastCompleted = completedAt

	return r.updateErr
}

type fakeFileRepo struct {
	files          map[string]*model.File
	fileByTypeErr  error
	byIDErr        error
	allFilesErr    error
	deleteErr      error
	replaceErr     error
	replaced       *model.File
	deletedUserID  string
	deletedFileID  string
	lastByIDUserID string
	lastByIDFileID string
}

func newFakeFileRepo() *fakeFileRepo {
	return &fakeFileRepo{files: map[string]*model.File{}}
}

func (r *fakeFileRepo) ByID(_ context.Context, userID, id string) (*model.File, error) {
	r.lastByIDUserID = userID
	r.lastByIDFileID = id
	if r.byIDErr != nil {
		return nil, r.byIDErr
	}

	file, ok := r.files[id]
	if !ok || file.UserID != userID {
		return nil, repository.ErrFileNotFound
	}

	return cloneFile(file), nil
}

func (r *fakeFileRepo) FileByType(_ context.Context, userID, ownerType, ownerID string, fileType model.FileType) (*model.File, error) {
	if r.fileByTypeErr != nil {
		return nil, r.fileByTypeErr
	}

	for _, file := range r.files {
		if file.UserID == userID && file.OwnerType == ownerType && file.OwnerID == ownerID && file.Type == fileType {
			return cloneFile(file), nil
		}
	}

	return nil, repository.ErrFileNotFound
}

func (r *fakeFileRepo) AllUserFiles(_ context.Context, userID string) ([]*model.File, error) {
	if r.allFilesErr != nil {
		return nil, r.allFilesErr
	}

	var files []*model.File
	for _, file := range r.files {
		if file.UserID == userID {
			files = append(files, cloneFile(file))
		}
	}

	return files, nil
}

func (r *fakeFileRepo) Delete(_ context.Context, userID, id string) error {
	r.deletedUserID = userID
	r.deletedFileID = id
	if r.deleteErr != nil {
		return r.deleteErr
	}

	delete(r.files, id)

	return nil
}

func (r *fakeFileRepo) ReplaceAvatar(_ context.Context, file *model.File) (*model.File, error) {
	r.replaced = cloneFile(file)
	if r.replaceErr != nil {
		return nil, r.replaceErr
	}

	var previous *model.File
	for id, existing := range r.files {
		if existing.UserID == file.UserID && existing.OwnerType == file.OwnerType && existing.OwnerID == file.OwnerID && existing.Type == model.FileTypeAvatar {
			previous = cloneFile(existing)
			delete(r.files, id)
		}
	}

	r.files[file.ID] = cloneFile(file)

	return previous, nil
}

type fakeStorage struct {
	putErr      error
	getErr      error
	deleteErr   error
	putKey      string
	putBody     []byte
	putOptions  storage.PutObjectOptions
	deletedKeys []string
	object      *storage.Object
}

func (s *fakeStorage) PutObject(_ context.Context, key string, body io.Reader, opts storage.PutObjectOptions) error {
	s.putKey = key
	s.putOptions = opts
	content, _ := io.ReadAll(body)
	s.putBody = content

	return s.putErr
}

func (s *fakeStorage) GetObject(context.Context, string) (*storage.Object, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}

	if s.object == nil {
		return nil, errMissingObject
	}

	return s.object, nil
}

func (s *fakeStorage) DeleteObject(_ context.Context, key string) error {
	s.deletedKeys = append(s.deletedKeys, key)

	return s.deleteErr
}

type readSeekCloser struct {
	*bytes.Reader
}

func (r readSeekCloser) Close() error {
	return nil
}

func validPNGMultipartFile(t *testing.T) (multipart.File, *multipart.FileHeader) {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, 4, 2))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}

	return readSeekCloser{Reader: bytes.NewReader(buf.Bytes())}, &multipart.FileHeader{Filename: "avatar.png"}
}

func testUser(t *testing.T, id, email, password string, _ bool) *model.User {
	t.Helper()

	user := &model.User{
		ID:        id,
		Email:     email,
		CreatedAt: timestamp.From(time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)),
	}
	if password != "" {
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			t.Fatalf("hash test password: %v", err)
		}

		hashString := string(hash)
		user.PasswordHash = &hashString
	}

	return user
}

func cloneProfile(profile *model.Profile) *model.Profile {
	if profile == nil {
		return nil
	}

	cloned := *profile

	return &cloned
}

func cloneSubscription(subscription *model.Subscription) *model.Subscription {
	if subscription == nil {
		return nil
	}

	cloned := *subscription

	return &cloned
}

func cloneGoal(goal *model.Goal) *model.Goal {
	if goal == nil {
		return nil
	}

	cloned := *goal

	return &cloned
}

func cloneGoalEntry(entry *model.GoalEntry) *model.GoalEntry {
	if entry == nil {
		return nil
	}

	cloned := *entry

	return &cloned
}

func cloneFile(file *model.File) *model.File {
	if file == nil {
		return nil
	}

	cloned := *file

	return &cloned
}

func cloneObjectCleanupJobs(jobs []*model.ObjectCleanupJob) []*model.ObjectCleanupJob {
	cloned := make([]*model.ObjectCleanupJob, 0, len(jobs))
	for _, job := range jobs {
		clonedJob := *job
		cloned = append(cloned, &clonedJob)
	}

	return cloned
}
