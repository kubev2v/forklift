package web

import (
	"fmt"
	"net"
	"regexp"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/kubev2v/forklift/pkg/lib/clusterprofile"
	"github.com/kubev2v/forklift/pkg/lib/inventory/container"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/lib/tlsconfig"
)

// Package logger.
var log = logging.WithName("web")

// Web server
type WebServer struct {
	// The optional port.  Default: 8080
	Port int
	// Allowed CORS origins.
	AllowedOrigins []string
	// Reference to the container.
	Container *container.Container
	// Handlers
	Handlers []RequestHandler
	// Compiled CORS origins.
	allowedOrigins []*regexp.Regexp
	// TLS.
	TLS struct {
		// Enabled.
		Enabled bool
		// Certificate path.
		Certificate string
		// Key path
		Key string
	}
	// Resolved TLS profile. Nil => resolved from the environment.
	TLSProfile *clusterprofile.Profile
}

// Start the web-server.
// Initializes `gin` with routes and CORS origins.
// Setup errors (broken TLS configuration or a listener that cannot be
// established) are returned before any goroutine is launched; the
// caller is expected to fail fast.
func (w *WebServer) Start(middleware ...gin.HandlerFunc) error {
	router := logging.GinEngine()
	router.Use(cors.New(cors.Config{
		AllowMethods:     []string{"GET"},
		AllowHeaders:     []string{"Authorization", "Origin"},
		AllowOriginFunc:  w.allow,
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	}))
	for _, h := range middleware {
		router.Use(h)
	}
	w.buildOrigins()
	w.addRoutes(router)
	if w.TLS.Enabled {
		profile := clusterprofile.OrDefault(w.TLSProfile)
		cfg, err := tlsconfig.Server(tlsconfig.Options{
			Profile:  profile,
			CertFile: w.TLS.Certificate,
			KeyFile:  w.TLS.Key,
		})
		if err != nil {
			return err
		}
		ln, err := net.Listen("tcp", w.address())
		if err != nil {
			return err
		}
		server := tlsconfig.NewServer(w.address(), router, cfg)
		go func() {
			if err := server.ServeTLS(ln, "", ""); err != nil {
				log.Error(err, "web: failed to start TLS server")
			}
		}()
	} else {
		go func() {
			if err := router.Run(w.address()); err != nil {
				log.Error(err, "web: failed to start server")
			}
		}()
	}

	log.V(3).Info(
		"web: engine started.",
		"address",
		w.address())
	return nil
}

// Determine the address.
func (w *WebServer) address() string {
	if w.Port == 0 {
		if w.TLS.Enabled {
			w.Port = 8443
		} else {
			w.Port = 8080
		}
	}

	return fmt.Sprintf(":%d", w.Port)
}

// Build a REGEX for each CORS origin.
func (w *WebServer) buildOrigins() {
	w.allowedOrigins = []*regexp.Regexp{}
	for _, r := range w.AllowedOrigins {
		expr, err := regexp.Compile(r)
		if err != nil {
			continue
		}
		w.allowedOrigins = append(w.allowedOrigins, expr)
	}
}

// Add the routes.
func (w *WebServer) addRoutes(r *gin.Engine) {
	for _, h := range w.Handlers {
		h.AddRoutes(r)
	}
}

// Called by `gin` to perform CORS authorization.
func (w *WebServer) allow(origin string) bool {
	for _, expr := range w.allowedOrigins {
		if expr.MatchString(origin) {
			return true
		}
	}

	return false
}
