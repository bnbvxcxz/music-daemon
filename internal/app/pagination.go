package app

// ClampPageLimit normalizes 1-based page and limit query parameters.
func ClampPageLimit(page, limit, defaultLimit, maxLimit int) (int, int) {
	if defaultLimit <= 0 {
		defaultLimit = 50
	}
	if maxLimit <= 0 {
		maxLimit = 200
	}
	if page < 1 {
		page = 1
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	return page, limit
}

// BuildPageMeta constructs pagination metadata for an already-sliced or SQL-paginated result set.
func BuildPageMeta(page, limit, total int) PageMeta {
	if limit <= 0 {
		limit = 50
	}
	if total < 0 {
		total = 0
	}
	totalPages := (total + limit - 1) / limit
	if totalPages < 1 {
		totalPages = 1
	}
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}
	return buildPageMeta(page, limit, total, totalPages)
}

func buildPageMeta(page, limit, total, totalPages int) PageMeta {
	start, end := 0, 0
	if total > 0 {
		start = (page-1)*limit + 1
		if start > total {
			start = total
		}
		end = min(page*limit, total)
	}
	return PageMeta{
		Page:       page,
		Limit:      limit,
		Total:      total,
		TotalPages: totalPages,
		Start:      start,
		End:        end,
		HasPrev:    page > 1,
		HasNext:    page < totalPages,
		PrevPage:   max(1, page-1),
		NextPage:   min(totalPages, page+1),
	}
}

// PaginateSlice slices items for the requested page and returns pagination metadata.
func PaginateSlice[T any](items []T, page, limit, defaultLimit int) ([]T, PageMeta) {
	if defaultLimit <= 0 {
		defaultLimit = 48
	}
	page, limit = ClampPageLimit(page, limit, defaultLimit, 200)
	total := len(items)
	meta := BuildPageMeta(page, limit, total)
	start := (meta.Page - 1) * meta.Limit
	if start > total {
		start = total
	}
	end := min(start+meta.Limit, total)
	return items[start:end], meta
}
