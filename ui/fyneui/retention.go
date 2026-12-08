package fyneui

import (
	"time"

	"github.com/bounce-chat/bounce/ui/i18n"
)

type retentionSelection struct {
	display string
	value   int64
}

var retentionOff = retentionSelection{
	display: i18n.RetentionOff(),
	value:   0,
}

var retentionOneHour = retentionSelection{
	display: i18n.Retention1Hour(),
	value:   int64((1 * time.Hour).Seconds()),
}

var retentionOneDay = retentionSelection{
	display: i18n.Retention1Day(),
	value:   int64((24 * time.Hour).Seconds()),
}

var retentionOneWeek = retentionSelection{
	display: i18n.Retention1Week(),
	value:   int64((7 * 24 * time.Hour).Seconds()),
}

var retentionFourWeeks = retentionSelection{
	display: i18n.Retention4Weeks(),
	value:   int64((4 * 7 * 24 * time.Hour).Seconds()),
}

var retentionSelections = []string{
	retentionOff.display,
	retentionOneHour.display,
	retentionOneDay.display,
	retentionOneWeek.display,
	retentionFourWeeks.display,
}

var retentionValues = map[string]int64{
	retentionOff.display:       retentionOff.value,
	retentionOneHour.display:   retentionOneHour.value,
	retentionOneDay.display:    retentionOneDay.value,
	retentionOneWeek.display:   retentionOneWeek.value,
	retentionFourWeeks.display: retentionFourWeeks.value,
}

var retentionNames = map[int64]string{
	retentionOff.value:       retentionOff.display,
	retentionOneHour.value:   retentionOneHour.display,
	retentionOneDay.value:    retentionOneDay.display,
	retentionOneWeek.value:   retentionOneWeek.display,
	retentionFourWeeks.value: retentionFourWeeks.display,
}

func refreshRetentionGlobals() {
	retentionOff.display = i18n.RetentionOff()
	retentionOneHour.display = i18n.Retention1Hour()
	retentionOneDay.display = i18n.Retention1Day()
	retentionOneWeek.display = i18n.Retention1Week()
	retentionFourWeeks.display = i18n.Retention4Weeks()

	retentionSelections = []string{
		retentionOff.display,
		retentionOneHour.display,
		retentionOneDay.display,
		retentionOneWeek.display,
		retentionFourWeeks.display,
	}
	retentionValues = map[string]int64{
		retentionOff.display:       retentionOff.value,
		retentionOneHour.display:   retentionOneHour.value,
		retentionOneDay.display:    retentionOneDay.value,
		retentionOneWeek.display:   retentionOneWeek.value,
		retentionFourWeeks.display: retentionFourWeeks.value,
	}
	retentionNames = map[int64]string{
		retentionOff.value:       retentionOff.display,
		retentionOneHour.value:   retentionOneHour.display,
		retentionOneDay.value:    retentionOneDay.display,
		retentionOneWeek.value:   retentionOneWeek.display,
		retentionFourWeeks.value: retentionFourWeeks.display,
	}
}

func getRetentionName(retention int64) string {
	if name, ok := retentionNames[retention]; ok {
		return name
	}
	return formatRetentionDuration(retention)
}

func formatRetentionDuration(seconds int64) string {
	const (
		minute = 60
		hour   = 3600
		day    = 86400
		week   = 604800
	)
	switch {
	case seconds <= 0:
		return i18n.RetentionDurationOff()
	case seconds%week == 0:
		return i18n.RetentionWeeks(int(seconds / week))
	case seconds%day == 0:
		return i18n.RetentionDays(int(seconds / day))
	case seconds%hour == 0:
		return i18n.RetentionHours(int(seconds / hour))
	case seconds >= minute:
		return i18n.RetentionMinutes(int(seconds / minute))
	default:
		return i18n.RetentionSeconds(int(seconds))
	}
}
