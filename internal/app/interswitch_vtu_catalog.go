package app

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"whatsapp-payment-demo/internal/store"
)

var nonPlanCodeCharacters = regexp.MustCompile(`[^A-Z0-9]+`)

// SyncInterswitchDataPlans replaces the four mobile-network catalogs with a
// validated snapshot of fixed-price Quickteller payment items. Set
// INTERSWITCH_VTU_SERVICE_IDS as comma-separated NETWORK=serviceID pairs, e.g.
// MTN=4444,AIRTEL=1234. Dynamic-price items are intentionally not sold as fixed
// bundles by the current data-order flow.
func (a *App) SyncInterswitchDataPlans(ctx context.Context) error {
	if !strings.EqualFold(a.cfg.DataProvider, "interswitch") || a.interswitch == nil {
		return fmt.Errorf("sync Interswitch data plans requires DATA_PROVIDER=interswitch")
	}
	if a.cfg.InterswitchVTUItemAmountUnit != "minor" && a.cfg.InterswitchVTUItemAmountUnit != "major" {
		return fmt.Errorf("INTERSWITCH_VTU_ITEM_AMOUNT_UNIT must be set to the provider-confirmed minor or major unit before catalog sync")
	}
	serviceIDs, err := parseInterswitchVTUServiceIDs(a.cfg.InterswitchVTUServiceIDs)
	if err != nil {
		return err
	}
	if len(serviceIDs) == 0 {
		return fmt.Errorf("INTERSWITCH_VTU_SERVICE_IDS must map at least one network to a Quickteller service ID")
	}

	categories, err := a.interswitch.GetVTUCategories(ctx)
	if err != nil {
		return fmt.Errorf("load Quickteller VTU categories: %w", err)
	}
	categoryID := 0
	for _, category := range categories {
		if strings.EqualFold(strings.TrimSpace(category.Name), "Mobile/Recharge") {
			categoryID = category.ID
			break
		}
	}
	if categoryID == 0 {
		return fmt.Errorf("Quickteller Mobile/Recharge category was not found")
	}
	billers, err := a.interswitch.GetVTUBillers(ctx, categoryID)
	if err != nil {
		return fmt.Errorf("load Quickteller Mobile/Recharge billers: %w", err)
	}
	billerIDs := make(map[int]struct{}, len(billers))
	for _, biller := range billers {
		billerIDs[biller.ID] = struct{}{}
	}

	plans := make([]store.DataPlan, 0)
	seenCodes := make(map[string]struct{})
	for _, network := range []string{"MTN", "AIRTEL", "GLO", "9MOBILE"} {
		serviceID, ok := serviceIDs[network]
		if !ok {
			continue
		}
		if _, ok := billerIDs[serviceID]; !ok {
			return fmt.Errorf("Quickteller service ID %d for %s was not returned under category %d", serviceID, network, categoryID)
		}
		items, err := a.interswitch.GetVTUPaymentItems(ctx, serviceID)
		if err != nil {
			return fmt.Errorf("load Quickteller payment items for %s service %d: %w", network, serviceID, err)
		}
		networkPlans := 0
		for _, item := range items {
			paymentCode := strings.TrimSpace(item.PaymentCode)
			if paymentCode == "" {
				return fmt.Errorf("Quickteller service %d returned a payment item without PaymentCode", serviceID)
			}
			if item.BillerID != "" && strings.TrimSpace(item.BillerID) != strconv.Itoa(serviceID) {
				return fmt.Errorf("Quickteller payment item %s has unexpected biller ID %q for service %d", paymentCode, item.BillerID, serviceID)
			}
			if item.BillerCategory != "" && strings.TrimSpace(item.BillerCategory) != strconv.Itoa(categoryID) {
				return fmt.Errorf("Quickteller payment item %s has unexpected category ID %q", paymentCode, item.BillerCategory)
			}
			if !item.IsAmountFixed {
				continue
			}
			if item.CurrencyCode != "" && item.CurrencyCode != "566" {
				return fmt.Errorf("Quickteller payment item %s for %s is not NGN", paymentCode, network)
			}
			amountKobo, err := parseInterswitchCatalogAmount(item.Amount, a.cfg.InterswitchVTUItemAmountUnit)
			if err != nil || amountKobo <= 0 {
				return fmt.Errorf("Quickteller fixed-price item %s for %s has invalid amount %q for configured unit %q", paymentCode, network, item.Amount, a.cfg.InterswitchVTUItemAmountUnit)
			}
			if err := a.interswitch.ValidateDataPlan(interswitchDataPlanCode(network, paymentCode), paymentCode, amountKobo); err != nil {
				return fmt.Errorf("Quickteller fixed-price item for %s: %w", network, err)
			}
			if _, exists := seenCodes[paymentCode]; exists {
				return fmt.Errorf("Quickteller returned duplicate PaymentCode %s", paymentCode)
			}
			seenCodes[paymentCode] = struct{}{}
			name := strings.TrimSpace(item.Name)
			if name == "" {
				return fmt.Errorf("Quickteller payment item %s for %s has no display name", paymentCode, network)
			}
			planCode := interswitchDataPlanCode(network, paymentCode)
			networkPlans++
			plans = append(plans, store.DataPlan{
				NetworkCode: network,
				Code:        planCode,
				DisplayName: name,
				DataSize:    extractDataSize(name),
				Validity:    extractValidity(name),
				PriceKobo:   amountKobo,
				ProviderSKU: paymentCode,
				Active:      true,
				SortOrder:   networkPlans * 10,
			})
		}
		if networkPlans == 0 {
			return fmt.Errorf("Quickteller service %d for %s returned no fixed-price data items", serviceID, network)
		}
		a.logger.InfoContext(ctx, "loaded Interswitch VTU catalog items", "network", network, "service_id", serviceID, "fixed_items", networkPlans, "total_items", len(items))
	}
	networks := []string{"MTN", "AIRTEL", "GLO", "9MOBILE"}
	if err := a.store.ReplaceDataPlansFromProvider(ctx, networks, plans); err != nil {
		return err
	}
	a.logger.InfoContext(ctx, "synchronized Interswitch data catalog", "mapped_networks", len(serviceIDs), "plans", len(plans))
	return nil
}

func parseInterswitchVTUServiceIDs(raw string) (map[string]int, error) {
	serviceIDs := make(map[string]int)
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		parts := strings.SplitN(entry, "=", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid INTERSWITCH_VTU_SERVICE_IDS entry %q; expected NETWORK=serviceID", entry)
		}
		network := strings.ToUpper(strings.TrimSpace(parts[0]))
		switch network {
		case "MTN", "AIRTEL", "GLO", "9MOBILE":
		default:
			return nil, fmt.Errorf("unsupported Quickteller data network %q", network)
		}
		serviceID, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil || serviceID <= 0 {
			return nil, fmt.Errorf("invalid Quickteller service ID for %s", network)
		}
		if _, exists := serviceIDs[network]; exists {
			return nil, fmt.Errorf("duplicate Quickteller service mapping for %s", network)
		}
		serviceIDs[network] = serviceID
	}
	return serviceIDs, nil
}

func interswitchDataPlanCode(network, paymentCode string) string {
	clean := nonPlanCodeCharacters.ReplaceAllString(strings.ToUpper(strings.TrimSpace(paymentCode)), "_")
	clean = strings.Trim(clean, "_")
	return "ISW_" + network + "_" + clean
}

func parseInterswitchCatalogAmount(raw, unit string) (int64, error) {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	switch unit {
	case "minor":
		return strconv.ParseInt(raw, 10, 64)
	case "major":
		parts := strings.Split(raw, ".")
		if len(parts) > 2 || parts[0] == "" || (len(parts) == 2 && len(parts[1]) > 2) {
			return 0, fmt.Errorf("invalid NGN major-unit amount")
		}
		naira, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || naira < 0 {
			return 0, fmt.Errorf("invalid NGN major-unit amount")
		}
		kobo := int64(0)
		if len(parts) == 2 {
			fraction := parts[1] + strings.Repeat("0", 2-len(parts[1]))
			kobo, err = strconv.ParseInt(fraction, 10, 64)
			if err != nil {
				return 0, fmt.Errorf("invalid NGN fraction")
			}
		}
		const maxInt64 = int64(^uint64(0) >> 1)
		if naira > (maxInt64-kobo)/100 {
			return 0, fmt.Errorf("NGN amount overflows kobo")
		}
		return naira*100 + kobo, nil
	default:
		return 0, fmt.Errorf("catalog amount unit must be explicitly configured as minor or major")
	}
}
