package api

import (
	"sync"

	"github.com/Publikey/runqy/alerts"
	"github.com/Publikey/runqy/autoscale"
	"github.com/Publikey/runqy/autoscale/provider"
	"github.com/Publikey/runqy/config"
	"github.com/Publikey/runqy/control"
	"github.com/Publikey/runqy/eta"
	queueworker "github.com/Publikey/runqy/queues"
	"github.com/Publikey/runqy/third_party/asynq"
	"github.com/Publikey/runqy/vaults"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// Global vault store for use by worker handshake (protected by mutex)
var (
	globalVaultStore   *vaults.Store
	globalVaultStoreMu sync.RWMutex
)

// GetVaultStore returns the global vault store (for use by worker handshake)
func GetVaultStore() *vaults.Store {
	globalVaultStoreMu.RLock()
	defer globalVaultStoreMu.RUnlock()
	return globalVaultStore
}

func SetupAPI(r *gin.Engine, qwStore *queueworker.Store, qwConfigDir string, cfg *config.Config, redisOpt asynq.RedisClientOpt, estimator *eta.Estimator) {
	adminKey := cfg.APIKey
	workerKey := cfg.WorkerAPIKey
	clientKey := cfg.ClientAPIKey

	// CLI API endpoints remain admin-only
	inspector := asynq.NewInspector(redisOpt)
	SetupCLIAPI(r, inspector, qwStore, adminKey, estimator)

	// ── Client routes ──────────────────────────────────────────────────────
	// GET /:uuid is public (UUID acts as a capability token)
	// POST /add and /add-batch require client (or admin) key
	router_predict := r.Group("queue")
	router_predict.GET("/:uuid", GetTaskStatus(estimator))
	router_predict.Use(AuthorizeRoles(adminKey, workerKey, clientKey, RoleClient))
	router_predict.POST("/add", AddTask(qwConfigDir, qwStore, estimator))
	router_predict.POST("/:uuid/cancel", CancelTask(inspector))
	router_predict.POST("/add-batch", AddTaskBatch(qwConfigDir, qwStore, estimator))

	// ── Worker routes ──────────────────────────────────────────────────────
	// Worker registration requires worker (or admin) key
	router_worker := r.Group("worker")
	router_worker.Use(AuthorizeRoles(adminKey, workerKey, clientKey, RoleWorker))
	router_worker.POST("/register", WorkerHandshake(qwStore, cfg))

	// ── Admin routes ───────────────────────────────────────────────────────
	// Queue config and worker management — admin only
	router_workers := r.Group("workers")
	router_workers.Use(AuthorizeRoles(adminKey, workerKey, clientKey, RoleAdmin))
	router_workers.GET("/config/:queue_name", GetQueueConfig(qwStore))
	router_workers.GET("", ListWorkers)
	router_workers.GET("/:worker_id", GetWorker)
	router_workers.GET("/queues", ListQueueConfigs(qwStore))
	router_workers.POST("/queues", CreateQueueConfig(qwStore))
	router_workers.DELETE("/queues/:queue_name", DeleteQueueConfig(qwStore))
	router_workers.POST("/queues/:queue_name/restore", RestoreQueueConfig(qwStore))
	router_workers.POST("/reload", ReloadQueueConfigs(qwStore, qwConfigDir))
}

// SetupVaultsAPI sets up the vaults API routes
func SetupVaultsAPI(r *gin.Engine, vaultStore *vaults.Store, apiKey string) {
	globalVaultStoreMu.Lock()
	globalVaultStore = vaultStore
	globalVaultStoreMu.Unlock()

	// Vaults API - all routes require API key authentication
	router_vaults := r.Group("/api/vaults")
	router_vaults.Use(Authorize(apiKey))

	// Vault CRUD
	router_vaults.GET("", ListVaults(vaultStore))
	router_vaults.POST("", CreateVault(vaultStore))
	router_vaults.GET("/:name", GetVault(vaultStore))
	router_vaults.DELETE("/:name", DeleteVault(vaultStore))

	// Vault entry CRUD
	router_vaults.POST("/:name/entries", SetEntry(vaultStore))
	router_vaults.GET("/:name/entries", ListEntries(vaultStore))
	router_vaults.DELETE("/:name/entries/:key", DeleteEntry(vaultStore))
}

// SetupAutoscaleAPI registers the GPU autoscaling routes (admin-only).
// SetupAlertsAPI registers the alerting endpoints (admin key).
func SetupAlertsAPI(r *gin.Engine, a *alerts.API, apiKey string) {
	grp := r.Group("/api/alerts")
	grp.Use(Authorize(apiKey))
	grp.GET("", gin.WrapF(a.Overview))
	grp.GET("/settings", gin.WrapF(a.GetSettings))
	grp.PUT("/settings", gin.WrapF(a.PutSettings))
	grp.POST("/test", gin.WrapF(a.Test))
}

// SetupControlAPI registers POST /api/control (admin): send a command to workers.
func SetupControlAPI(r *gin.Engine, a *control.API, apiKey string) {
	r.POST("/api/control", Authorize(apiKey), gin.WrapF(a.Send))
}

func SetupAutoscaleAPI(r *gin.Engine, instanceStore *autoscale.Store, providerStore *provider.Store, rdb redis.Cmdable, apiKey string) {
	grp := r.Group("/api/autoscale")
	grp.Use(Authorize(apiKey))

	// Status + instance protection
	grp.GET("/status", AutoscaleStatus(instanceStore, rdb))
	grp.GET("/instances/:id/logs", InstanceLogs(instanceStore, providerStore))
	grp.POST("/instances/:id/protect", ProtectInstance(instanceStore))
	grp.POST("/instances/:id/unprotect", UnprotectInstance(instanceStore))
	grp.POST("/queues/:queue/resume", ResumeAutoscaleQueue(rdb))

	// Provider config CRUD (vault-independent, encrypted at rest)
	grp.GET("/provider-types", ListProviderTypes())
	grp.GET("/providers", ListAutoscaleProviders(providerStore))
	grp.POST("/providers", CreateAutoscaleProvider(providerStore))
	grp.GET("/providers/:name", GetAutoscaleProvider(providerStore))
	grp.PUT("/providers/:name", UpdateAutoscaleProvider(providerStore))
	grp.DELETE("/providers/:name", DeleteAutoscaleProvider(providerStore))
}
