package in

import "github.com/gofiber/fiber/v2"

// ManifestHandler says to the Midaz Console how to show this plugin.
type ManifestHandler struct{ PluginHost string }

// GetManifest returns the microfrontend manifest of the plugin.
func (h *ManifestHandler) GetManifest(c *fiber.Ctx) error {
	return c.JSON(fiber.Map{
		"name":        appName,
		"version":     "1.0.0",
		"displayName": "Acquirer Receivables & Settlement",
		"description": "Multi-tenant card acquirers agenda orchestration and settlement of bank deposits against expected receivables",
		"category":    "reconciliation",
		"icon":        "CreditCard",
		"routes": []fiber.Map{
			{
				"path":         "/receivables",
				"label":        "Receivables Agenda",
				"componentUrl": "/remoteEntry.js",
				"scope":        "midazReceivables",
				"module":       "./ReceivablesDashboard",
			},
			{
				"path":         "/receivables/connections",
				"label":        "Acquirer Connections",
				"componentUrl": "/remoteEntry.js",
				"scope":        "midazReceivables",
				"module":       "./ConnectionsManager",
			},
			{
				"path":         "/receivables/reconciliation",
				"label":        "Settlement Reconciliation",
				"componentUrl": "/remoteEntry.js",
				"scope":        "midazReceivables",
				"module":       "./ReconciliationView",
			},
		},
		"configuration": fiber.Map{
			"supportedAcquirers": []string{"SUMUP", "PAGBANK", "ADITUM"},
			"pluginHost":         h.PluginHost,
		},
	})
}
