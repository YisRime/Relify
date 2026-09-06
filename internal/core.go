package internal

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
)

// DriverFactory 根据平台属性构建驱动实例。
type DriverFactory func(Properties) (Driver, error)

// factories 将已注册的驱动名映射到其工厂函数。
var factories = make(map[string]DriverFactory)

// RegisterDriver 注册驱动工厂，供平台按名称引用。
func RegisterDriver(name string, f DriverFactory) { factories[name] = f }

// Registry 持有所有已实例化的驱动以及各驱动上报的路由策略。
type Registry struct {
	// drivers 将平台 ID 映射到运行中的驱动实例。
	drivers map[string]Driver

	// routes 将平台 ID 映射到 Init 返回的路由策略。
	routes map[string]RoutePolicy
}

// NewRegistry 创建空的驱动注册表。
func NewRegistry() *Registry {
	return &Registry{
		drivers: make(map[string]Driver),
		routes:  make(map[string]RoutePolicy),
	}
}

// Register 以平台 ID 为键保存已初始化的驱动。
func (r *Registry) Register(name string, d Driver) { r.drivers[name] = d }

// GetDriver 返回为某平台 ID 注册的驱动。
func (r *Registry) GetDriver(name string) (Driver, bool) {
	d, ok := r.drivers[name]
	return d, ok
}

// GetRoutePolicy 返回某平台驱动上报的路由策略。
func (r *Registry) GetRoutePolicy(name string) RoutePolicy { return r.routes[name] }

// GetAllDrivers 返回所有已注册驱动的映射表。
func (r *Registry) GetAllDrivers() map[string]Driver { return r.drivers }

// Core 将配置、路由器、存储和所有驱动连接在一起。
type Core struct {
	// Config 是应用配置。
	Config *Config

	// Router 在桥接节点之间路由事件。
	Router *Router

	// Registry 持有所有驱动实例。
	Registry *Registry

	// Store 持久化桥接组和消息映射。
	Store *Store
}

// NewCore 打开存储并实例化所有已启用的平台驱动。
func NewCore(config *Config) (*Core, error) {
	store, err := NewStore(filepath.Join("data", "relify.db"), config.RetentDay)
	if err != nil {
		return nil, err
	}
	registry := NewRegistry()
	router := NewRouter(config, registry, store)
	core := &Core{
		Config:   config,
		Router:   router,
		Registry: registry,
		Store:    store,
	}
	for name, platConf := range config.Platforms {
		if !platConf.Enabled {
			continue
		}
		create, ok := factories[platConf.Driver]
		if !ok {
			_ = store.Close()
			return nil, fmt.Errorf("Unknown Driver %s For Platform %s", platConf.Driver, name)
		}
		driver, err := create(platConf.Config)
		if err != nil {
			_ = store.Close()
			return nil, fmt.Errorf("Platform %s Init Failed: %w", name, err)
		}
		core.Registry.Register(name, driver)
	}
	return core, nil
}

// Start 并发初始化所有驱动并记录它们上报的路由策略。
func (c *Core) Start(ctx context.Context) error {
	drivers := c.Registry.GetAllDrivers()
	count := len(drivers)

	// result 是在通道上收集的单个驱动 Init 结果。
	type result struct {
		// key 是该驱动的平台 ID。
		key string

		// name 是驱动上报的名称。
		name string

		// policy 是驱动上报的路由策略。
		policy RoutePolicy

		// err 携带 Init 失败（如有）。
		err error
	}
	resultChan := make(chan result, count)
	for key, drv := range drivers {
		go func(k string, d Driver) {
			name, policy, err := d.Init(ctx, c.Router)
			resultChan <- result{k, name, policy, err}
		}(key, drv)
	}
	var loaded []string
	var failed []string
	for i := 0; i < count; i++ {
		res := <-resultChan
		if res.err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", res.key, res.err))
			continue
		}
		c.Registry.routes[res.key] = res.policy
		loaded = append(loaded, fmt.Sprintf("%s(%s)", res.key, res.policy))
	}
	if len(failed) > 0 {
		slog.Warn("Drivers Load Failed", "loaded", loaded, "failed", failed)
	} else {
		slog.Info("Drivers Loaded", "drivers", loaded)
	}
	return nil
}

// Stop 并发停止所有驱动，并关闭路由器和存储。
func (c *Core) Stop(ctx context.Context) error {
	var wg sync.WaitGroup
	for _, d := range c.Registry.GetAllDrivers() {
		wg.Add(1)
		go func(drv Driver) {
			defer wg.Done()
			drv.Stop(ctx)
		}(d)
	}
	wg.Wait()
	c.Router.Stop()
	return c.Store.Close()
}
