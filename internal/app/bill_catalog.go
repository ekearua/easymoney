package app

import (
	"html"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"whatsapp-payment-demo/internal/ports"
)

type billProduct struct {
	Key         string
	Label       string
	Description string
	Kind        string
	CategoryIDs []int
}

var billWhitespace = regexp.MustCompile(`\s+`)
var billDayCount = regexp.MustCompile(`(?i)\b(\d+)[\s-]*days?\b`)
var billWeekCount = regexp.MustCompile(`(?i)\b(\d+)[\s-]*weeks?\b`)
var billMonthCount = regexp.MustCompile(`(?i)\b(\d+)[\s-]*months?\b`)

func billProducts(categories []ports.BillCategory) []billProduct {
	products := make([]billProduct, 0, len(categories))
	productIndexes := map[string]int{}

	for _, category := range categories {
		if category.ID <= 0 || excludedQuicktellerCategory(category.ID) {
			continue
		}

		kind := billCategoryKind(category.Name)
		key := "category:" + strconv.Itoa(category.ID)
		label := cleanBillText(category.Name)
		description := cleanBillText(category.Description)

		switch {
		case kind == "airtime":
			key = "airtime"
			label = "Airtime"
			description = "Mobile top-ups and recharges"
		case kind == "data":
			key = "data"
			label = "Mobile data"
			description = "Data plans from mobile networks"
		}

		if index, exists := productIndexes[key]; exists {
			products[index].CategoryIDs = append(products[index].CategoryIDs, category.ID)
			continue
		}

		productIndexes[key] = len(products)
		products = append(products, billProduct{
			Key:         key,
			Label:       label,
			Description: description,
			Kind:        kind,
			CategoryIDs: []int{category.ID},
		})
	}

	sort.SliceStable(products, func(i, j int) bool {
		rank := func(product billProduct) int {
			switch product.Key {
			case "airtime":
				return 0
			case "data":
				return 1
			default:
				return 2
			}
		}
		left, right := rank(products[i]), rank(products[j])
		if left != right {
			return left < right
		}
		return strings.ToLower(products[i].Label) < strings.ToLower(products[j].Label)
	})
	return products
}

func billProductByKey(categories []ports.BillCategory, key string) (billProduct, bool) {
	for _, product := range billProducts(categories) {
		if product.Key == key {
			return product, true
		}
	}
	return billProduct{}, false
}

func billProductKind(name string) string {
	n := strings.ToLower(cleanBillText(name))
	switch {
	case strings.Contains(n, "data"):
		return "data"
	case strings.Contains(n, "airtime"), strings.Contains(n, "air time"),
		strings.Contains(n, "mobile recharge"), strings.Contains(n, "recharge"):
		return "airtime"
	default:
		return billCategoryKind(n)
	}
}

func billCategoryIDs(values string) []int {
	ids := make([]int, 0)
	seen := map[int]bool{}
	for _, value := range strings.Split(values, ",") {
		id, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

func billCategoryIDsString(ids []int) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		if id > 0 {
			parts = append(parts, strconv.Itoa(id))
		}
	}
	return strings.Join(parts, ",")
}

func excludedQuicktellerCategory(id int) bool {
	// These live Quickteller categories were observed to contain no billers or
	// duplicate a category already listed in the chooser.
	return id == 55 || id == 60 || id == 68
}

func cleanBillText(value string) string {
	return billWhitespace.ReplaceAllString(strings.TrimSpace(html.UnescapeString(value)), " ")
}

func cleanBillItemName(value string) string {
	return cleanBillText(value)
}

func billBillerLabel(biller ports.BillBiller) string {
	switch biller.ID {
	case 908, 205, 3961:
		return "T2 (9mobile)"
	default:
		return cleanBillText(biller.Name)
	}
}

func billItemIsFixed(kind string, item ports.BillItem) bool {
	if item.AmountKobo <= 0 {
		return false
	}
	if item.IsAmountFixed {
		return true
	}
	// Quickteller currently marks prepaid data and TV bundles as variable even
	// when their returned amount is the actual bundle price. For other bill
	// types, retain the provider's fixed/variable flag.
	return kind == "data" || kind == "cable"
}

func roundBillPriceUpToNaira(amountKobo int64) int64 {
	if amountKobo <= 0 {
		return amountKobo
	}
	return ((amountKobo + 99) / 100) * 100
}

func billValidity(name string) (string, string) {
	text := strings.ToLower(cleanBillItemName(name))
	if strings.Contains(text, "weekend") {
		return "weekend", "Weekend"
	}
	if match := billDayCount.FindStringSubmatch(text); len(match) == 2 {
		count, _ := strconv.Atoi(match[1])
		switch count {
		case 1:
			return "daily", "Daily"
		case 2:
			return "two_days", "2 days"
		case 7:
			return "weekly", "Weekly"
		case 14:
			return "two_weeks", "2 weeks"
		case 30:
			return "monthly", "Monthly"
		case 60:
			return "two_months", "2 months"
		case 90:
			return "three_months", "3 months"
		case 180:
			return "six_months", "6 months"
		case 365:
			return "annual", "Annual"
		}
	}
	if match := billWeekCount.FindStringSubmatch(text); len(match) == 2 {
		count, _ := strconv.Atoi(match[1])
		switch count {
		case 1:
			return "weekly", "Weekly"
		case 2:
			return "two_weeks", "2 weeks"
		}
	}
	if match := billMonthCount.FindStringSubmatch(text); len(match) == 2 {
		count, _ := strconv.Atoi(match[1])
		switch count {
		case 1:
			return "monthly", "Monthly"
		case 2:
			return "two_months", "2 months"
		case 3:
			return "three_months", "3 months"
		case 6:
			return "six_months", "6 months"
		case 12:
			return "annual", "Annual"
		}
	}
	if strings.Contains(text, "daily") {
		return "daily", "Daily"
	}
	if strings.Contains(text, "weekly") {
		return "weekly", "Weekly"
	}
	if strings.Contains(text, "monthly") {
		return "monthly", "Monthly"
	}
	if strings.Contains(text, "annual") || strings.Contains(text, "yearly") {
		return "annual", "Annual"
	}
	if strings.Contains(text, "night") {
		return "night", "Night only"
	}
	return "other", "Other / validity not stated"
}

func billValidityChoices(items []ports.BillItem) []webFlowOption {
	type validityChoice struct {
		key   string
		label string
		count int
	}
	counts := map[string]*validityChoice{}
	for _, item := range items {
		if isExcludedMobileDataItem(item.Name) {
			continue
		}
		key, label := billValidity(item.Name)
		choice := counts[key]
		if choice == nil {
			choice = &validityChoice{key: key, label: label}
			counts[key] = choice
		}
		choice.count++
	}

	order := []string{"daily", "two_days", "weekend", "weekly", "two_weeks", "monthly", "two_months", "three_months", "six_months", "annual", "night", "other"}
	options := make([]webFlowOption, 0, len(counts))
	for _, key := range order {
		choice := counts[key]
		if choice == nil {
			continue
		}
		options = append(options, webFlowOption{
			Value:       choice.key,
			Label:       choice.label,
			Description: strconv.Itoa(choice.count) + " plans",
			Kind:        "data",
		})
	}
	return options
}

func isExcludedMobileDataItem(name string) bool {
	text := strings.ToLower(cleanBillItemName(name))
	return strings.HasPrefix(text, "router_") ||
		strings.HasPrefix(text, "mifi_") ||
		strings.HasPrefix(text, "glotv_") ||
		strings.Contains(text, "router unlimited") ||
		strings.Contains(text, "mifi")
}
