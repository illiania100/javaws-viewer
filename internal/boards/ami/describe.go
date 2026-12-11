package ami

import (
	"fmt"

	"javawsviewer/internal/boards/ami/ivtp"
	"javawsviewer/internal/core"
)

// DescribeControl renders selected IVTP control messages for the session
// log. Unknown messages return "" (the caller hex-dumps short bodies).
func (driver) DescribeControl(h core.ControlEvent, body []byte) string {
	switch h.Type {
	case ivtp.TypePowerStatus:
		return fmt.Sprintf("power status=%d", h.Status)
	case ivtp.TypeGetKeyboardLED:
		if len(body) > 0 {
			return fmt.Sprintf("keyboard LED=0x%02x", body[0])
		}
	case ivtp.TypeGetUSBMouseMode:
		if len(body) > 0 {
			return fmt.Sprintf("mouse mode=%d", body[0])
		}
	case ivtp.TypeDisplayLockSet:
		if len(body) > 0 {
			return fmt.Sprintf("display lock=%d", body[0])
		}
	case ivtp.TypeMediaLicenseStatus:
		return fmt.Sprintf("media license status=%d", h.Status)
	case ivtp.TypeMediaState:
		return fmt.Sprintf("media state=%d", h.Status)
	}
	return ""
}
