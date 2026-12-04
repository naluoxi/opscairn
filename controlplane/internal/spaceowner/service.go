package spaceowner

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net"
	"regexp"
	"sync"
	"time"
)

var validKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

type Service struct {
	backend   Backend
	address   string
	now       func() time.Time
	mu        sync.Mutex
	leases    map[string]Lease
	flows     map[string]map[net.Conn]struct{}
	quotaMu   sync.Mutex
	reserved  map[string]int64
	fileSlots chan struct{}
	flowSlots chan struct{}
}

func NewService(backend Backend, address string) (*Service, error) {
	if backend == nil {
		return nil, ErrInvalid
	}
	if _, _, err := net.SplitHostPort(address); err != nil {
		return nil, ErrInvalid
	}
	return &Service{
		backend:   backend,
		address:   address,
		now:       time.Now,
		leases:    make(map[string]Lease),
		flows:     make(map[string]map[net.Conn]struct{}),
		reserved:  make(map[string]int64),
		fileSlots: make(chan struct{}, 64),
		flowSlots: make(chan struct{}, 64),
	}, nil
}

func spaceName(userKey string) string {
	sum := sha256.Sum256([]byte(userKey))
	return hex.EncodeToString(sum[:16])
}

func leaseKey(userKey, leaseID string) string { return userKey + "/" + leaseID }

func (s *Service) EnsureSpace(ctx context.Context, userKey string, capacity int64) (Space, error) {
	if !validKey.MatchString(userKey) || capacity < MinCapacity || capacity > MaxCapacity {
		return Space{}, ErrInvalid
	}
	return s.backend.EnsureSpace(ctx, userKey, capacity)
}

func (s *Service) Stats(ctx context.Context, userKey string) (Space, error) {
	if !validKey.MatchString(userKey) {
		return Space{}, ErrInvalid
	}
	space, err := s.backend.Stats(ctx, userKey)
	if err != nil {
		return Space{}, err
	}
	s.quotaMu.Lock()
	space.ReservedBytes = s.reserved[userKey]
	s.quotaMu.Unlock()
	return space, nil
}

func (s *Service) reserveUpload(ctx context.Context, userKey string, size int64) (int64, func(), error) {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	space, err := s.backend.Stats(ctx, userKey)
	if err != nil {
		return 0, nil, err
	}
	available := max(int64(0), space.CapacityBytes-space.UsedBytes-space.StagingBytes-s.reserved[userKey])
	available = min(available, max(int64(0), space.FilesystemAvailableBytes-s.reserved[userKey]))
	budget := size
	if size < 0 {
		budget = available
	}
	if budget > available || budget < 0 {
		return 0, nil, ErrNoSpace
	}
	s.reserved[userKey] += budget
	var once sync.Once
	return budget, func() {
		once.Do(func() {
			s.quotaMu.Lock()
			defer s.quotaMu.Unlock()
			if cache, ok := s.backend.(interface{ InvalidateUsage(string) }); ok {
				cache.InvalidateUsage(userKey)
			}
			s.reserved[userKey] -= budget
		})
	}, nil
}

func (s *Service) validExpiry(expires time.Time) bool {
	now := s.now()
	return expires.After(now) && !expires.After(now.Add(MaxLeaseTTL))
}

func (s *Service) Acquire(ctx context.Context, userKey, leaseID string, expires time.Time) (Lease, error) {
	return s.acquire(ctx, userKey, leaseID, expires, false)
}

func (s *Service) acquire(ctx context.Context, userKey, leaseID string, expires time.Time, internal bool) (Lease, error) {
	if !validKey.MatchString(userKey) || !validKey.MatchString(leaseID) || !s.validExpiry(expires) {
		return Lease{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := leaseKey(userKey, leaseID)
	if current, ok := s.leases[key]; ok {
		if !current.ExpiresAt.After(s.now()) {
			if err := s.releaseLocked(ctx, key); err != nil {
				return Lease{}, err
			}
		} else {
			current.ExpiresAt = expires.UTC()
			s.leases[key] = current
			return current, nil
		}
	}
	if _, err := s.backend.Stats(ctx, userKey); err != nil {
		return Lease{}, err
	}
	if len(s.leases) >= 1024 {
		return Lease{}, ErrUnavailable
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return Lease{}, ErrUnavailable
	}
	sum := sha256.Sum256([]byte(key))
	name := hex.EncodeToString(sum[:12])
	lease := Lease{LeaseID: leaseID, UserKey: userKey, ExpiresAt: expires.UTC(), Address: s.address, Share: "ocs_" + name, Username: "ocl_" + name, Password: base64.RawURLEncoding.EncodeToString(secret), Internal: internal}
	clear(secret)
	if err := s.backend.CreateLease(ctx, lease); err != nil {
		return Lease{}, err
	}
	s.leases[key] = lease
	return lease, nil
}

func (s *Service) Renew(ctx context.Context, userKey, leaseID string, expires time.Time) (Lease, error) {
	if !validKey.MatchString(userKey) || !validKey.MatchString(leaseID) || !s.validExpiry(expires) {
		return Lease{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := leaseKey(userKey, leaseID)
	lease, ok := s.leases[key]
	if !ok || !lease.ExpiresAt.After(s.now()) {
		return Lease{}, ErrNotFound
	}
	lease.ExpiresAt = expires.UTC()
	s.leases[key] = lease
	return lease, nil
}

func (s *Service) Release(ctx context.Context, userKey, leaseID string) error {
	if !validKey.MatchString(userKey) || !validKey.MatchString(leaseID) {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.releaseLocked(ctx, leaseKey(userKey, leaseID))
}

func (s *Service) releaseLocked(ctx context.Context, key string) error {
	lease, ok := s.leases[key]
	if !ok {
		return nil
	}
	lease.ExpiresAt = s.now()
	s.leases[key] = lease
	for conn := range s.flows[key] {
		_ = conn.Close()
	}
	delete(s.flows, key)
	if err := s.backend.RemoveLease(ctx, lease); err != nil {
		return err // Keep the record so cleanup can retry revocation.
	}
	delete(s.leases, key)
	return nil
}

// DialLease connects only to the internal SMB listener and closes the stream
// when the caller, lease, or personal-space service ends.
func (s *Service) DialLease(ctx context.Context, userKey, leaseID string) (net.Conn, error) {
	if !validKey.MatchString(userKey) || !validKey.MatchString(leaseID) {
		return nil, ErrInvalid
	}
	select {
	case s.flowSlots <- struct{}{}:
	default:
		return nil, ErrUnavailable
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", s.address)
	if err != nil {
		<-s.flowSlots
		return nil, ErrStorageUnavailable
	}
	untrack, err := s.trackFlow(userKey, leaseID, conn)
	if err != nil {
		conn.Close()
		<-s.flowSlots
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	return &leaseConn{Conn: conn, release: func() {
		stop()
		untrack()
		<-s.flowSlots
	}}, nil
}

type leaseConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *leaseConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

func (s *Service) trackFlow(userKey, leaseID string, conn net.Conn) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := leaseKey(userKey, leaseID)
	lease, ok := s.leases[key]
	if !ok || !lease.ExpiresAt.After(s.now()) {
		return nil, ErrNotFound
	}
	if s.flows[key] == nil {
		s.flows[key] = make(map[net.Conn]struct{})
	}
	s.flows[key][conn] = struct{}{}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.flows[key], conn)
	}, nil
}

// RunExpiry keeps credential lifetime independent of a Panel connection.
func (s *Service) RunExpiry(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			for key, lease := range s.leases {
				if !lease.ExpiresAt.After(s.now()) {
					cleanupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
					_ = s.releaseLocked(cleanupCtx, key)
					cancel()
				}
			}
			s.mu.Unlock()
		}
	}
}

func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var result error
	for key := range s.leases {
		if err := s.releaseLocked(ctx, key); err != nil {
			result = err
		}
	}
	return result
}
