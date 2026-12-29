package capture

import (
	"errors"
	"fmt"
)

var (
	// ErrSPSNotFound indicates no H.264 SPS (NAL type 7) was found in the input.
	ErrSPSNotFound = errors.New("h264 sps not found")
	// ErrTruncatedSPS indicates the SPS bitstream ended before required fields were parsed.
	ErrTruncatedSPS = errors.New("h264 sps truncated")
)

// ProbeSPS parses the first valid H.264 Sequence Parameter Set (NAL unit type 7)
// from an Annex B byte stream (or raw SPS NAL unit) and returns the decoded display
// width and height after applying frame cropping.
func ProbeSPS(data []byte) (width, height int, err error) {
	if len(data) == 0 {
		return 0, 0, ErrSPSNotFound
	}

	nals := splitAnnexBNALs(data)
	if len(nals) == 0 {
		// Fallback for a raw single NAL unit without Annex B start code.
		if (data[0]&0x80) == 0 && (data[0]&0x1F) == 7 {
			nals = [][]byte{data}
		} else {
			return 0, 0, ErrSPSNotFound
		}
	}

	var lastErr error
	foundSPS := false
	for _, nal := range nals {
		if len(nal) == 0 {
			continue
		}
		if (nal[0]&0x80) != 0 || (nal[0]&0x1F) != 7 {
			continue
		}
		foundSPS = true
		w, h, parseErr := parseSPSNAL(nal[1:])
		if parseErr == nil {
			return w, h, nil
		}
		lastErr = parseErr
	}

	if !foundSPS {
		return 0, 0, ErrSPSNotFound
	}
	return 0, 0, lastErr
}

// splitAnnexBNALs splits an Annex B stream by 0x000001 and 0x00000001 start codes.
func splitAnnexBNALs(data []byte) [][]byte {
	type startCode struct {
		pos int
		len int
	}
	var starts []startCode
	for i := 0; i < len(data)-2; {
		if i+3 < len(data) && data[i] == 0x00 && data[i+1] == 0x00 && data[i+2] == 0x00 && data[i+3] == 0x01 {
			starts = append(starts, startCode{pos: i, len: 4})
			i += 4
			continue
		}
		if data[i] == 0x00 && data[i+1] == 0x00 && data[i+2] == 0x01 {
			starts = append(starts, startCode{pos: i, len: 3})
			i += 3
			continue
		}
		i++
	}
	if len(starts) == 0 {
		return nil
	}

	nals := make([][]byte, 0, len(starts))
	for i, sc := range starts {
		start := sc.pos + sc.len
		end := len(data)
		if i+1 < len(starts) {
			end = starts[i+1].pos
		}
		if start < end {
			nals = append(nals, data[start:end])
		}
	}
	return nals
}

// removeEmulationPreventionBytes converts NAL payload bytes to RBSP by stripping
// the 0x03 byte from 0x00 0x00 0x03 sequences (ISO/IEC 14496-10 §7.3.1).
func removeEmulationPreventionBytes(in []byte) []byte {
	out := make([]byte, 0, len(in))
	zeros := 0
	for _, b := range in {
		if zeros >= 2 && b == 0x03 {
			zeros = 0
			continue
		}
		out = append(out, b)
		if b == 0x00 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

func isHighProfile(profileIDC uint64) bool {
	switch profileIDC {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		return true
	default:
		return false
	}
}

func parseSPSNAL(payload []byte) (int, int, error) {
	rbsp := removeEmulationPreventionBytes(payload)
	br := &bitReader{data: rbsp}

	profileIDC, err := br.readBits(8)
	if err != nil {
		return 0, 0, err
	}
	// constraint_set0..5_flags + reserved_zero_2bits
	if _, err := br.readBits(8); err != nil {
		return 0, 0, err
	}
	// level_idc
	if _, err := br.readBits(8); err != nil {
		return 0, 0, err
	}
	// seq_parameter_set_id
	if _, err := br.readUE(); err != nil {
		return 0, 0, err
	}

	chromaFormatIDC := uint64(1) // default 4:2:0 per H.264 §7.4.2.1.1
	separateColourPlane := uint64(0)

	if isHighProfile(profileIDC) {
		chromaFormatIDC, err = br.readUE()
		if err != nil {
			return 0, 0, err
		}
		if chromaFormatIDC > 3 {
			return 0, 0, fmt.Errorf("invalid chroma_format_idc: %d", chromaFormatIDC)
		}
		if chromaFormatIDC == 3 {
			separateColourPlane, err = br.readBits(1)
			if err != nil {
				return 0, 0, err
			}
		}
		// bit_depth_luma_minus8
		if _, err := br.readUE(); err != nil {
			return 0, 0, err
		}
		// bit_depth_chroma_minus8
		if _, err := br.readUE(); err != nil {
			return 0, 0, err
		}
		// qpprime_y_zero_transform_bypass_flag
		if _, err := br.readBits(1); err != nil {
			return 0, 0, err
		}
		seqScalingMatrixPresent, err := br.readBits(1)
		if err != nil {
			return 0, 0, err
		}
		if seqScalingMatrixPresent == 1 {
			limit := 8
			if chromaFormatIDC == 3 {
				limit = 12
			}
			for i := 0; i < limit; i++ {
				present, err := br.readBits(1)
				if err != nil {
					return 0, 0, err
				}
				if present == 1 {
					size := 16
					if i >= 6 {
						size = 64
					}
					if err := skipScalingList(br, size); err != nil {
						return 0, 0, err
					}
				}
			}
		}
	}

	// log2_max_frame_num_minus4
	if _, err := br.readUE(); err != nil {
		return 0, 0, err
	}

	picOrderCntType, err := br.readUE()
	if err != nil {
		return 0, 0, err
	}
	switch picOrderCntType {
	case 0:
		if _, err := br.readUE(); err != nil {
			return 0, 0, err
		}
	case 1:
		if _, err := br.readBits(1); err != nil {
			return 0, 0, err
		}
		if _, err := br.readSE(); err != nil {
			return 0, 0, err
		}
		if _, err := br.readSE(); err != nil {
			return 0, 0, err
		}
		numRefFramesInCycle, err := br.readUE()
		if err != nil {
			return 0, 0, err
		}
		if numRefFramesInCycle > 255 {
			return 0, 0, fmt.Errorf("invalid num_ref_frames_in_pic_order_cnt_cycle: %d", numRefFramesInCycle)
		}
		for i := uint64(0); i < numRefFramesInCycle; i++ {
			if _, err := br.readSE(); err != nil {
				return 0, 0, err
			}
		}
	case 2:
		// No additional fields.
	default:
		return 0, 0, fmt.Errorf("invalid pic_order_cnt_type: %d", picOrderCntType)
	}

	// max_num_ref_frames
	if _, err := br.readUE(); err != nil {
		return 0, 0, err
	}
	// gaps_in_frame_num_value_allowed_flag
	if _, err := br.readBits(1); err != nil {
		return 0, 0, err
	}

	picWidthInMbsMinus1, err := br.readUE()
	if err != nil {
		return 0, 0, err
	}
	picHeightInMapUnitsMinus1, err := br.readUE()
	if err != nil {
		return 0, 0, err
	}
	frameMbsOnlyFlag, err := br.readBits(1)
	if err != nil {
		return 0, 0, err
	}
	if frameMbsOnlyFlag == 0 {
		// mb_adaptive_frame_field_flag
		if _, err := br.readBits(1); err != nil {
			return 0, 0, err
		}
	}
	// direct_8x8_inference_flag
	if _, err := br.readBits(1); err != nil {
		return 0, 0, err
	}

	frameCroppingFlag, err := br.readBits(1)
	if err != nil {
		return 0, 0, err
	}
	var cropLeft, cropRight, cropTop, cropBottom uint64
	if frameCroppingFlag == 1 {
		if cropLeft, err = br.readUE(); err != nil {
			return 0, 0, err
		}
		if cropRight, err = br.readUE(); err != nil {
			return 0, 0, err
		}
		if cropTop, err = br.readUE(); err != nil {
			return 0, 0, err
		}
		if cropBottom, err = br.readUE(); err != nil {
			return 0, 0, err
		}
	}

	chromaArrayType := chromaFormatIDC
	if separateColourPlane == 1 {
		chromaArrayType = 0
	}

	var cropUnitX, cropUnitY uint64
	switch chromaArrayType {
	case 0:
		cropUnitX = 1
		cropUnitY = 2 - frameMbsOnlyFlag
	case 1:
		cropUnitX = 2
		cropUnitY = 2 * (2 - frameMbsOnlyFlag)
	case 2:
		cropUnitX = 2
		cropUnitY = 1 * (2 - frameMbsOnlyFlag)
	case 3:
		cropUnitX = 1
		cropUnitY = 1 * (2 - frameMbsOnlyFlag)
	default:
		return 0, 0, fmt.Errorf("invalid chromaArrayType: %d", chromaArrayType)
	}

	rawWidth := (picWidthInMbsMinus1 + 1) * 16
	rawHeight := (2 - frameMbsOnlyFlag) * (picHeightInMapUnitsMinus1 + 1) * 16
	cropX := (cropLeft + cropRight) * cropUnitX
	cropY := (cropTop + cropBottom) * cropUnitY
	if cropX >= rawWidth || cropY >= rawHeight {
		return 0, 0, errors.New("invalid h264 crop dimensions")
	}

	width := int(rawWidth - cropX)
	height := int(rawHeight - cropY)
	if width <= 0 || height <= 0 {
		return 0, 0, errors.New("invalid h264 dimensions")
	}
	return width, height, nil
}

func skipScalingList(br *bitReader, size int) error {
	lastScale := int64(8)
	nextScale := int64(8)
	for j := 0; j < size; j++ {
		if nextScale != 0 {
			deltaScale, err := br.readSE()
			if err != nil {
				return err
			}
			nextScale = (lastScale + deltaScale + 256) % 256
		}
		if nextScale != 0 {
			lastScale = nextScale
		}
	}
	return nil
}

type bitReader struct {
	data   []byte
	bitPos int
}

func (r *bitReader) readBits(n int) (uint64, error) {
	if n < 0 || n > 64 {
		return 0, fmt.Errorf("invalid bit count: %d", n)
	}
	if r.bitPos+n > len(r.data)*8 {
		return 0, ErrTruncatedSPS
	}
	var val uint64
	for i := 0; i < n; i++ {
		byteIdx := r.bitPos / 8
		bitIdx := 7 - (r.bitPos % 8)
		bit := (r.data[byteIdx] >> bitIdx) & 1
		val = (val << 1) | uint64(bit)
		r.bitPos++
	}
	return val, nil
}

func (r *bitReader) readUE() (uint64, error) {
	leadingZeros := 0
	for {
		bit, err := r.readBits(1)
		if err != nil {
			return 0, err
		}
		if bit == 1 {
			break
		}
		leadingZeros++
		if leadingZeros > 31 {
			return 0, errors.New("exp-golomb overflow")
		}
	}
	if leadingZeros == 0 {
		return 0, nil
	}
	suffix, err := r.readBits(leadingZeros)
	if err != nil {
		return 0, err
	}
	return ((uint64(1) << leadingZeros) - 1) + suffix, nil
}

func (r *bitReader) readSE() (int64, error) {
	codeNum, err := r.readUE()
	if err != nil {
		return 0, err
	}
	if codeNum%2 == 1 {
		return int64((codeNum + 1) / 2), nil
	}
	return -int64(codeNum / 2), nil
}
