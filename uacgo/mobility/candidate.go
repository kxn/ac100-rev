package mobility

// Candidate is the 0x20-byte neighbor record consumed by the active
// roam_nbr_select @0x004e5638, not the older unused _roaming_nbr_select helper.
type Candidate struct {
	AP                   string
	Radio, WLAN, Channel uint8
	BSSID                MAC
	Band                 int
	RSSI                 int8
	Rate                 int
	Load                 uint8
}

// The firmware quicksort's tie behavior is part of selection. Do not introduce
// an AP-ID/client-count tiebreaker or replace it with an unrelated sort.
func firmwareQuickSort[T any](rows []T, low, high int, compare func(T, T) int) {
	for low < high {
		pivot := rows[low]
		left, right := low, high
		for left < right {
			for compare(rows[right], pivot) >= 0 && right > left {
				right--
			}
			if left != right {
				rows[left] = rows[right]
				left++
			}
			for compare(rows[left], pivot) <= 0 && left < right {
				left++
			}
			if left != right {
				rows[right] = rows[left]
				right--
			}
		}
		rows[left] = pivot
		if low < left {
			firmwareQuickSort(rows, low, left-1, compare)
		}
		low = left + 1
	}
}
