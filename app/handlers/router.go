package handlers

import (
	"net/http"
	"net/url"
	"time"

	_ "github.com/swaggo/files" // swagger embed files

	"github.com/augustin-wien/augustina-backend/config"
	"github.com/augustin-wien/augustina-backend/database"
	"github.com/augustin-wien/augustina-backend/middlewares"
	"github.com/augustin-wien/augustina-backend/utils"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/go-chi/httprate"
	httpSwagger "github.com/swaggo/http-swagger"
)

// isAllowedOrigin reports whether the given CORS origin is permitted. It allows the
// configured frontend URL (exact match), and — only when allowLocalhost is set — any
// localhost/loopback origin, matching on the parsed host so that lookalike domains such as
// "http://localhost.evil.com" are rejected.
//
// allowLocalhost is tied to development mode on purpose. Together with AllowCredentials, a
// blanket localhost allowance means any page served from the visitor's own machine — a local
// dev server, an Electron app, some tool's built-in web UI — can make credentialed requests
// against a production API and read the answers.
func isAllowedOrigin(frontendURL, origin string, allowLocalhost bool) bool {
	if origin == "" {
		return false
	}
	if origin == frontendURL {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if !allowLocalhost {
		return false
	}
	host := u.Hostname() // strips any port
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// GetRouter creates a new chi Router and mounts all handlers
func GetRouter() (r *chi.Mux) {
	r = chi.NewRouter()
	// Mount all Middleware here
	// Add request IDs and structured request logging middleware
	r.Use(middleware.RequestID)
	r.Use(middlewares.RequestLogger)
	r.Use(middlewares.StripAuthHeaders)

	// Check that FRONTEND_URL is configured
	frontendURL := config.Config.FrontendURL
	if frontendURL == "" {
		log.Fatal("FRONTEND_URL is not set in config")
	}

	// Use a conservative AllowOriginFunc instead of permissive origin globs. isAllowedOrigin
	// parses the origin and matches on the exact host so that attacker-controlled domains
	// such as "http://localhost.evil.com" cannot slip past a naive prefix check.
	corsHandler := cors.Handler(cors.Options{
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-CSRF-Token"},
		ExposedHeaders:   []string{"Link", "X-Request-Id"},
		AllowCredentials: true,
		MaxAge:           300,
		AllowOriginFunc: func(r *http.Request, origin string) bool {
			return isAllowedOrigin(frontendURL, origin, config.Config.Development)
		},
	})

	// Use CORS handler with Chi router. It runs before the blocking middlewares below so
	// that their responses still carry the CORS headers: a browser shown a bare 403 without
	// them reports only "No 'Access-Control-Allow-Origin' header", hiding the real status.
	r.Use(corsHandler)

	// Security middlewares: Block suspicious IPs and requests
	r.Use(middlewares.FilterBlockedIPs)
	r.Use(middlewares.BlockSuspiciousRequests)

	// Basic rate limiting: limit by IP to 100 requests per minute (tunable)
	r.Use(httprate.LimitByIP(500, 1*time.Minute))

	r.Use(middleware.Recoverer)

	// Compress text responses for clients that accept it; images are compressed already
	r.Use(middleware.Compress(5, "application/json", "text/css", "text/csv", "text/plain"))

	// Basic security headers to harden the application surface
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Prevent clickjacking
			w.Header().Set("X-Frame-Options", "DENY")
			// Reduce MIME based attacks
			w.Header().Set("X-Content-Type-Options", "nosniff")
			// Content Security Policy - restrict what resources can be loaded by the browser
			w.Header().Set("Content-Security-Policy", "default-src 'self'")
			// Referrer policy
			w.Header().Set("Referrer-Policy", "no-referrer")
			// XSS protection (legacy, harmless to enable)
			w.Header().Set("X-XSS-Protection", "1; mode=block")
			// HSTS only when TLS is in use
			if r.TLS != nil {
				w.Header().Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains; preload")
			}
			next.ServeHTTP(w, r)
		})
	})

	// Health endpoints for load balancers
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		// Check DB readiness
		if database.Db.EntClient == nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		// Connection check
		if _, err := database.Db.GetHelloWorld(); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	// Swagger documentation - only expose in development mode to avoid leaking API docs or
	// generated files that may contain example credentials. The `Development` flag is set
	// from the environment in `config.Config`.
	if config.Config.Development {
		r.Get("/swagger/*", httpSwagger.Handler(
			httpSwagger.URL("http://localhost:3000/docs/swagger.json"),
		))
	}
	// Only serve repository docs in development. Serving repo documentation from the
	// application in production can leak sensitive example data (credentials, tokens,
	// verification keys). Keep docs available for local development but do not expose
	// them publicly when `Development` is false.
	if config.Config.Development {
		fsDocs := http.FileServer(http.Dir("docs"))
		r.Handle("/docs/*", http.StripPrefix("/docs/", fsDocs))
	}

	// Flour integration is disabled globally.

	// Odoo integration - NO strict security middlewares (BlockBadUserAgents, BlockFakeBrowsers, BlockMaliciousPatterns)
	// to allow external software like Odoo to communicate without being blocked.
	// The routes always exist so the integration can be switched on in the settings without a
	// restart; while no Odoo webhook URL is set they answer 404. /api/flour is the name the
	// Odoo API had after the Flour plugin was split off, so both paths serve it.
	r.Route("/api/odoo", odooRoutes)
	r.Route("/api/flour", odooRoutes)

	// Payment service providers
	r.Route("/api/webhooks/vivawallet", func(r chi.Router) {
		r.Post("/success/", VivaWalletWebhookSuccess)
		r.Get("/success/", VivaWalletVerificationKey)
		r.Post("/failure/", VivaWalletWebhookFailure)
		r.Get("/failure/", VivaWalletVerificationKey)
		r.Post("/price/", VivaWalletWebhookPrice)
		r.Get("/price/", VivaWalletVerificationKey)
	})

	// Apply strict security middlewares to all remaining routes
	r.Group(func(r chi.Router) {
		r.Use(middlewares.BlockBadUserAgents)
		r.Use(middlewares.BlockFakeBrowsers)
		r.Use(middlewares.BlockMaliciousPatterns)

		// Protected routes
		r.Group(func(r chi.Router) {
			r.Use(middleware.Timeout(60 * time.Second)) // 60 seconds
			r.Use(middlewares.AuthMiddleware)
			r.Get("/api/auth/hello/", HelloWorldAuth)
		})

		// Public routes
		r.Get("/api/hello/", HelloWorld)
		r.Route("/api/settings", func(r chi.Router) {
			r.Get("/", getSettings)
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.AdminAuthMiddleware)
				r.Get("/admin/", getSettingsAdmin)
				r.Put("/", updateSettings)
				r.Put("/css/", updateCSS)
				r.Post("/wordpress-invite/test/", testWordPressInvite)
				r.Post("/nextcloud/test/", testNextcloud)
				r.Get("/system/health/", getSystemHealth)
			})
		})

		r.With(httprate.LimitByIP(5, 1*time.Minute)).Post("/api/feedback/", SendFeedback)

		// Vendors
		r.Route("/api/vendors", func(r chi.Router) {
			r.Get("/check/{licenseID}/", CheckVendorsLicenseID)
			r.Get("/check/{licenseID}/steckbrief/", GetPublicVendorSteckbrief)
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.AdminAuthMiddleware)
				r.Get("/", ListVendors)
				r.Post("/recalculate-balances/", RecalculateAllVendorBalances)
				r.Get("/statistics/", ListVendorUsageStatistics)
				r.Post("/", CreateVendor)
				r.Get("/{vendorid}/locations/", ListVendorLocations)
				r.Post("/{vendorid}/locations/", CreateVendorLocation)
				r.Patch("/{vendorid}/locations/{id}/", UpdateVendorLocation)
				r.Delete("/{vendorid}/locations/{id}/", DeleteVendorLocation)
				r.Post("/{vendorid}/password-reset-email/", SendVendorPasswordResetEmail)
				r.Post("/{vendorid}/verify-email/", SendVendorVerifyEmail)
				r.Get("/{vendorid}/comments/", ListVendorComments)
				r.Post("/{vendorid}/comments/", CreateVendorComment)
				r.Delete("/{vendorid}/comments/{id}/", DeleteVendorComment)
				r.Patch("/{vendorid}/comments/{id}/", UpdateVendorComment)
				r.Get("/{vendorid}/steckbrief/", GetVendorSteckbrief)
				r.Put("/{vendorid}/steckbrief/", UpdateVendorSteckbrief)
				r.Post("/{vendorid}/steckbrief/image/", UploadVendorSteckbriefImage)
				r.Delete("/{vendorid}/steckbrief/image/", DeleteVendorSteckbriefImage)

				r.Post("/{licenseID}/pos-order/", CreatePOSOrder)
				r.Get("/{licenseID}/pos-orders/", ListPOSOrdersForVendor)
				r.Post("/{licenseID}/id-scan/", ScanVendorIDCard)
				r.Post("/{licenseID}/nextcloud-folder/", OpenVendorNextcloudFolder)

				r.Route("/{id}", func(r chi.Router) {
					r.Put("/", UpdateVendor)
					r.Delete("/", DeleteVendor)
					r.Get("/", GetVendor)
				})
			})
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.VendorAuthMiddleware)
				r.Get("/me/", GetVendorOverview)
			})
		})

		// Items
		r.Route("/api/items", func(r chi.Router) {
			r.Get("/", ListItems)
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.AdminAuthMiddleware)
				r.Get("/backoffice/", ListItemsBackoffice)
				r.Get("/licensegroups/", ListLicenseGroups)
				r.Get("/wordpress-issue/", CheckWordPressIssue)
				r.Get("/archived/", ListArchivedItems)
				r.Post("/", CreateItem)
				r.Route("/{id}", func(r chi.Router) {
					r.Put("/", UpdateItem)
					r.Delete("/", DeleteItem)
					r.Post("/restore/", RestoreItem)
					r.Post("/notify-abonements/", NotifyAbonementsOnlineIssue)
					r.Get("/notify-abonements/", GetOnlineIssueMailStatus)
					r.Get("/pdf/", GetItemPDF)
				})
			})
		})

		// Shop campaigns
		r.Route("/api/campaigns", func(r chi.Router) {
			r.Get("/active/", ListActiveCampaigns)
			r.Post("/{id}/view/", TrackCampaignView)
			r.Post("/{id}/click/", TrackCampaignClick)
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.AdminAuthMiddleware)
				r.Get("/", ListCampaigns)
				r.Post("/", CreateCampaign)
				r.Put("/{id}/", UpdateCampaign)
				r.Delete("/{id}/", DeleteCampaign)
				r.Post("/{id}/image/", UploadCampaignImage)
				r.Delete("/{id}/image/", DeleteCampaignImage)
			})
		})

		// Outgoing mails
		r.Route("/api/mail-tasks", func(r chi.Router) {
			r.Use(middlewares.AuthMiddleware)
			r.Use(middlewares.AdminAuthMiddleware)
			r.Get("/", ListMailTasks)
			r.Post("/retry-failed/", RetryFailedMailTasks)
			r.Get("/{id}/", GetMailTask)
			r.Post("/{id}/retry/", RetryMailTask)
		})

		// Accounting report of a month or another period
		r.Route("/api/reports", func(r chi.Router) {
			r.Use(middlewares.AuthMiddleware)
			r.Use(middlewares.AdminAuthMiddleware)
			r.Get("/last/", GetLastReport)
			r.Route("/monthly/{month}", func(r chi.Router) {
				r.Get("/", GetMonthlyReport)
				r.Get("/csv/", GetMonthlyReportCSV)
				r.Get("/pdf/", GetMonthlyReportPDF)
				r.Post("/send/", SendMonthlyReport)
			})
			r.Route("/period", func(r chi.Router) {
				r.Get("/", GetPeriodReport)
				r.Get("/csv/", GetPeriodReportCSV)
				r.Get("/pdf/", GetPeriodReportPDF)
				r.Post("/send/", SendPeriodReport)
			})
		})

		// Payment orders
		r.Route("/api/orders", func(r chi.Router) {
			r.Post("/", CreatePaymentOrder)
			r.Get("/verify/", VerifyPaymentOrder)
			r.Get("/voucher-pdf/", GetOrderVoucherPDF)
			r.Post("/failure/", ReportPaymentFailure)
			r.Get("/failure/{orderCode}/", GetPaymentFailure)
			r.Post("/failure/{orderCode}/retry/", RetryPaymentOrder)
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.AdminAuthMiddleware)
				r.Get("/unverified/", ListUnverifiedOrders)
				r.Get("/verified/", ListVerifiedOrders)
				r.Get("/statistics/", ListOrderStatistics)
				r.Get("/unverified/code/{orderCode}/verify/", AdminVerifyPaymentOrderByCode)
				r.Post("/unverified/code/{orderCode}/transactionID/", AdminAddTransactionIDToOrder)
				r.Get("/unsynced/", ListUnsyncedOrders)
				r.Post("/resend/{orderID}/", ResendOdooWebhook)
				r.Post("/{orderID}/resend-mail/", ResendOrderMail)
			})
		})

		// Customer self-service
		r.Route("/api/customers", func(r chi.Router) {
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.CustomerAuthMiddleware)
				r.Get("/me/abonements/", ListMyAbonements)
				r.Get("/me/payments/", ListMyPayments)
			})
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.AdminAuthMiddleware)
				r.Get("/", ListCustomers)
				r.Post("/", CreateCustomer)
				r.Route("/{id}", func(r chi.Router) {
					r.Get("/", GetCustomer)
					r.Put("/", UpdateCustomer)
					r.Delete("/", DeleteCustomer)
					r.Get("/abonements/", ListAbonementsByCustomer)
					r.Post("/password-reset-email/", SendCustomerPasswordResetEmail)
					r.Post("/verify-email/", SendCustomerVerifyEmail)
				})
			})
		})

		// Abonements (admin)
		// Abonement gift vouchers
		r.Route("/api/vouchers", func(r chi.Router) {
			r.Group(func(r chi.Router) {
				// Few attempts per client so codes can't be guessed; keyed by the client
				// behind the proxy, otherwise all customers would share one limit
				r.Use(httprate.Limit(10, 1*time.Minute, httprate.WithKeyFuncs(func(r *http.Request) (string, error) {
					return utils.ReadUserIP(r), nil
				})))
				r.Post("/check/", CheckVoucher)
				r.Post("/redeem/", RedeemVoucher)
			})
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.AdminAuthMiddleware)
				r.Get("/", ListVouchers)
				r.Route("/{id}", func(r chi.Router) {
					r.Get("/pdf/", GetVoucherPDF)
					r.Post("/resend/", ResendVoucher)
					r.Post("/disable/", DisableVoucher)
					r.Post("/enable/", EnableVoucher)
				})
			})
		})

		r.Route("/api/newsletter", func(r chi.Router) {
			r.Group(func(r chi.Router) {
				r.Use(requireNewsletterEnabled)
				byClient := httprate.WithKeyFuncs(func(r *http.Request) (string, error) {
					return utils.ReadUserIP(r), nil
				})
				r.With(httprate.Limit(30, 1*time.Minute, byClient)).Get("/captcha/", GetNewsletterCaptcha)
				r.With(httprate.Limit(10, 10*time.Minute, byClient)).Post("/subscribe/", SubscribeNewsletter)
				r.With(httprate.Limit(20, 1*time.Minute, byClient)).Post("/confirm/", ConfirmNewsletter)
				r.With(httprate.Limit(20, 1*time.Minute, byClient)).Post("/unsubscribe/", UnsubscribeNewsletter)
			})
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.AdminAuthMiddleware)
				r.Get("/subscribers/", ListNewsletterSubscribers)
				r.Post("/subscribers/", CreateNewsletterSubscriber)
				r.Put("/subscribers/synced/", SetNewsletterSynced)
				r.Route("/subscribers/{id}", func(r chi.Router) {
					r.Delete("/", DeleteNewsletterSubscriber)
					r.Post("/unsubscribe/", UnsubscribeNewsletterSubscriber)
					r.Post("/resend/", ResendNewsletterConfirmation)
				})
			})
		})

		r.Route("/api/abonements", func(r chi.Router) {
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.AdminAuthMiddleware)
				r.Get("/", ListAbonements)
				r.Post("/", CreateAbonement)
				r.Get("/active/", ListActiveAbonementsWithCustomers)
				r.Get("/by-date/", GetActiveAbonementsByDate)
				r.Route("/{id}", func(r chi.Router) {
					r.Get("/", GetAbonement)
					r.Put("/", UpdateAbonement)
					r.Delete("/", DeleteAbonement)
				})
			})
		})

		// POS accounting (all vendors)
		r.Route("/api/pos-orders", func(r chi.Router) {
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.AdminAuthMiddleware)
				r.Get("/", ListAllPOSOrders)
			})
		})

		// Payments from other sales channels on the VivaWallet account
		r.Route("/api/external-payments", func(r chi.Router) {
			r.Use(middlewares.AuthMiddleware)
			r.Use(middlewares.AdminAuthMiddleware)
			r.Get("/", ListExternalPayments)
		})

		// Payments
		r.Route("/api/payments", func(r chi.Router) {
			r.Group(func(r chi.Router) {
				r.Use(middlewares.AuthMiddleware)
				r.Use(middlewares.AdminAuthMiddleware)
				r.Get("/", ListPayments)
				r.Post("/", CreatePayment)
				r.Post("/batch/", CreatePayments)
				r.Get("/forpayout/", ListPaymentsForPayout)
				r.Get("/statistics/", ListPaymentsStatistics)
				r.Post("/payout/", CreatePaymentPayout)
			})
		})

		r.Route("/api/locations", func(r chi.Router) {
			r.Use(middlewares.AuthMiddleware)
			r.Use(middlewares.AdminAuthMiddleware)
			r.Get("/", ListAllVendorLocations)
			r.Post("/", CreateLocation)
			r.Patch("/{id}/", UpdateLocation)
			r.Delete("/{id}/", DeleteLocation)
		})

		// Online Map
		r.Group(func(r chi.Router) {
			r.Use(middlewares.AuthMiddleware)
			r.Use(middlewares.AdminAuthMiddleware)
			r.Get("/api/map/", GetVendorLocations)
		})

		// PDF Upload
		r.Route("/api/pdf", func(r chi.Router) {
			r.Get("/{id}/validate/", validatePDFLink)
			r.Get("/{id}/", downloadPDF)
		})

		// Mail templates management
		r.Route("/api/mail-templates", func(r chi.Router) {
			r.Use(middlewares.AuthMiddleware)
			r.Use(middlewares.AdminAuthMiddleware)
			r.Get("/", ListMailTemplates)
			r.Get("/{name}/", GetMailTemplate)
			r.Group(func(r chi.Router) {
				r.Post("/", CreateOrUpdateMailTemplate)
				r.Post("/{name}/send/", SendMailTemplateTest)
				r.Delete("/{name}/", DeleteMailTemplate)
			})
		})

		// Mount static file servers in img folder
		r.Get("/img/thumbs/*", serveThumbnail)
		r.Handle("/img/*", http.StripPrefix("/img/", serveImages(noDirListingFS{http.Dir("img")})))

		// Mount style.css file server and always serve the same file
		fsCSS := http.FileServer(noDirListingFS{http.Dir("public")})
		r.Handle("/public/*", http.StripPrefix("/public/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			fsCSS.ServeHTTP(w, r)
		})))

	})

	// Teach the security middlewares which paths this application serves. The scanner
	// blocklist matches on substrings, several of which also occur in our own routes -
	// "/admin/" matches "/api/settings/admin/" - and a hit there answers 403 and blocks the
	// caller's IP for 24 hours. Registered after all routes so the routing tree is complete.
	middlewares.SetRouteMatcher(func(method, path string) bool {
		// CORS preflights arrive as OPTIONS, for which no handlers are registered, so match
		// the methods the preflight could be asking about instead.
		if method == http.MethodOptions {
			for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
				if r.Match(chi.NewRouteContext(), m, path) {
					return true
				}
			}
			return false
		}
		return r.Match(chi.NewRouteContext(), method, path)
	})

	return r
}

// odooEnabled hides the Odoo API while the integration is switched off in the settings
func odooEnabled(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if config.Config.OdooWebhookURL == "" {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// odooRoutes is the API Odoo uses to manage vendors, items and payouts
func odooRoutes(r chi.Router) {
	r.Use(odooEnabled)
	r.Use(middlewares.AuthMiddleware)
	r.Use(middlewares.OdooAuthMiddleware)
	r.Route("/vendors", func(r chi.Router) {

		r.Put("/license/{licenseID}/", UpdateVendorByLicenseID)
		r.Get("/license/{licenseID}/", GetVendorByLicenseID)

		r.Put("/{id}/", UpdateVendor)
		r.Delete("/{id}/", DeleteVendor)
		r.Get("/{id}/", GetVendor)
		r.Post("/", CreateVendor)

	})
	r.Route("/payments", func(r chi.Router) {
		r.Post("/payout/", CreatePaymentPayout)
	})
	r.Route("/items", func(r chi.Router) {
		r.Get("/", ListItemsBackoffice)
		r.Post("/", CreateItem)
		r.Route("/{id}", func(r chi.Router) {
			r.Put("/", UpdateItem)
			r.Delete("/", DeleteItem)
		})
	})
}
