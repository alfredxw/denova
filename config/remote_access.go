package config

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	LocalHTTPHost = "127.0.0.1"
	LANHTTPHost   = "0.0.0.0"
)

var (
	ErrRemoteAccessUsernameRequired = errors.New("remote access username required")
	ErrRemoteAccessPasswordRequired = errors.New("remote access password required")
)

type RemoteAccessConfig struct {
	DataDir        string
	AllowLANAccess bool
	Username       string
	PasswordHash   string
}

func HTTPListenHost(allowLANAccess bool) string {
	if allowLANAccess {
		return LANHTTPHost
	}
	return LocalHTTPHost
}

func HTTPURL(host string, port int) string {
	if port <= 0 {
		port = 7789
	}
	return "http://" + host + ":" + strconv.Itoa(port)
}

func LocalHTTPURL(port int) string { return HTTPURL("localhost", port) }
func LANHTTPURL(port int) string   { return HTTPURL(LANAddress(), port) }

var lanAddressCache struct {
	mu        sync.Mutex
	address   string
	expiresAt time.Time
}

func LANAddress() string {
	now := time.Now()
	lanAddressCache.mu.Lock()
	if lanAddressCache.address != "" && now.Before(lanAddressCache.expiresAt) {
		cached := lanAddressCache.address
		lanAddressCache.mu.Unlock()
		return cached
	}
	lanAddressCache.mu.Unlock()

	address := LANHTTPHost
	if addrs, err := lanInterfaceAddresses(); err == nil {
		address = selectLANAddress(addrs)
	}
	lanAddressCache.mu.Lock()
	lanAddressCache.address, lanAddressCache.expiresAt = address, now.Add(5*time.Second)
	lanAddressCache.mu.Unlock()
	return address
}

func selectLANAddress(addrs []net.Addr) string {
	fallback := LANHTTPHost
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		if ip := ipNet.IP.To4(); ip == nil || !ip.IsGlobalUnicast() || (ip[0] == 198 && (ip[1] == 18 || ip[1] == 19)) {
			continue
		} else if ip.IsPrivate() {
			return ip.String()
		} else if fallback == LANHTTPHost {
			fallback = ip.String()
		}
	}
	return fallback
}

func PrepareUserSettingsForWrite(existing, incoming Settings) (Settings, error) {
	if incoming.GameCreationDefaults != nil || incoming.GameLastCreation != nil {
		return Settings{}, fmt.Errorf("game creation defaults belong to a Project")
	}
	out := preserveTerminalCommandRegistryPresence(incoming)
	out.AgentQuickPrompts, out.AgentApprovalRules = normalizeAgentQuickPrompts(out.AgentQuickPrompts), NormalizeAgentApprovalRules(out.AgentApprovalRules)
	for _, err := range []error{
		validateSettingsCheckpointGuidance(out),
		ValidateAgentApprovalRules(out.AgentApprovalRules),
		validateTerminalCommands(out.TerminalCommands),
		validateAgentQuickPrompts(out.AgentQuickPrompts),
	} {
		if err != nil {
			return Settings{}, err
		}
	}
	out.RemoteAccessUsername = strings.TrimSpace(out.RemoteAccessUsername)
	if out.RemoteAccessPassword != "" {
		hash, err := HashRemoteAccessPassword(out.RemoteAccessPassword)
		if err != nil {
			return Settings{}, err
		}
		out.RemoteAccessPasswordHash = hash
	} else if out.RemoteAccessPasswordHash == "" {
		out.RemoteAccessPasswordHash = existing.RemoteAccessPasswordHash
	}
	out.RemoteAccessPassword, out.RemoteAccessPasswordSet = "", out.RemoteAccessPasswordHash != ""
	if out.AllowLANAccess != nil && *out.AllowLANAccess {
		if out.RemoteAccessUsername == "" {
			return Settings{}, ErrRemoteAccessUsernameRequired
		}
		if out.RemoteAccessPasswordHash == "" {
			return Settings{}, ErrRemoteAccessPasswordRequired
		}
	}
	return out, nil
}

func HashRemoteAccessPassword(password string) (string, error) {
	if password = strings.TrimSpace(password); password == "" {
		return "", ErrRemoteAccessPasswordRequired
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hash remote access password: %w", err)
	}
	return string(hash), nil
}

func CheckRemoteAccessPassword(hash, password string) bool {
	return hash != "" && password != "" && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}
