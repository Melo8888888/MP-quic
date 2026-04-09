package quic

import (
	"fmt"
	"os"
	"time"

	"github.com/ZHJBOBO/multipath-quic-go/ackhandler"
	"github.com/ZHJBOBO/multipath-quic-go/internal/protocol"
	"github.com/ZHJBOBO/multipath-quic-go/internal/utils"
	"github.com/ZHJBOBO/multipath-quic-go/internal/wire"
)

type scheduler struct {
	quotas map[protocol.PathID]uint

	schedulerType string

	// Receiver-driven controller reference (set during session setup)
	rdController *ReceiverDrivenController

	// XLINK state
	xlinkState *xlinkSchedulerState

	// MAMS state
	mamsState *mamsSchedulerState
}

func (sch *scheduler) setup() {
	sch.quotas = make(map[protocol.PathID]uint)
	
	//sch.zcpClientLogger = "D:\\all_corpus\\zcp_client_packets_path.csv"
	//fClient, err := os.Create(sch.zcpClientLogger)
	//if err != nil {
	//	fmt.Println(err)
	//}
	//// close the file with defer
	//defer fClient.Close()
	//// write a string
	//io.WriteString(fClient, "streamID,connectionID,pathID,sntPkts,sntRetrans,sntLost,rcvPkts,pth.rttStats.SmoothedRTT() \n")
	//
	//sch.zcpServerLogger = "D:\\all_corpus\\zcp_server_packets_path.csv"
	//fServer, err := os.Create(sch.zcpServerLogger)
	//if err != nil {
	//	fmt.Println(err)
	//}
	//// close the file with defer
	//defer fServer.Close()
	//// write a string
	//io.WriteString(fServer, "streamID,connectionID,pathID,sntPkts,sntRetrans,sntLost,rcvPkts,pth.rttStats.SmoothedRTT() \n")

}

func (sch *scheduler) getRetransmission(s *session) (hasRetransmission bool, retransmitPacket *ackhandler.Packet, pth *path) {
	// check for retransmissions first
	for {
		// TODO add ability to reinject on another path
		// XXX We need to check on ALL paths if any packet should be first retransmitted
		s.pathsLock.RLock()
	retransmitLoop:
		for _, pthTmp := range s.paths {
			retransmitPacket = pthTmp.sentPacketHandler.DequeuePacketForRetransmission()
			if retransmitPacket != nil {
				pth = pthTmp
				break retransmitLoop
			}
		}
		s.pathsLock.RUnlock()
		if retransmitPacket == nil {
			break
		}
		hasRetransmission = true

		if retransmitPacket.EncryptionLevel != protocol.EncryptionForwardSecure {
			if s.handshakeComplete {
				// Don't retransmit handshake packets when the handshake is complete
				continue
			}
			utils.Debugf("\tDequeueing handshake retransmission for packet 0x%x", retransmitPacket.PacketNumber)
			return
		}
		utils.Debugf("\tDequeueing retransmission of packet 0x%x from path %d", retransmitPacket.PacketNumber, pth.pathID)
		// resend the frames that were in the packet
		for _, frame := range retransmitPacket.GetFramesForRetransmission() {
			switch f := frame.(type) {
			case *wire.StreamFrame:
				s.streamFramer.AddFrameForRetransmission(f)
			case *wire.WindowUpdateFrame:
				// only retransmit WindowUpdates if the stream is not yet closed and the we haven't sent another WindowUpdate with a higher ByteOffset for the stream
				// XXX Should it be adapted to multiple paths?
				currentOffset, err := s.flowControlManager.GetReceiveWindow(f.StreamID)
				if err == nil && f.ByteOffset >= currentOffset {
					s.packer.QueueControlFrame(f, pth)
				}
			case *wire.PathsFrame:
				// Schedule a new PATHS frame to send
				s.schedulePathsFrame()
			default:
				s.packer.QueueControlFrame(frame, pth)
			}
		}
	}
	return
}

func (sch *scheduler) selectPathRoundRobin(s *session, hasRetransmission bool, hasStreamRetransmission bool, fromPth *path) *path {
	//cyb
	//fmt.Println("---selectPathRoundRobin start ----")
	if sch.quotas == nil {
		sch.setup()
	}

	// XXX Avoid using PathID 0 if there is more than 1 path
	if len(s.paths) <= 1 {
		if !hasRetransmission && !s.paths[protocol.InitialPathID].SendingAllowed() {
			return nil
		}
		return s.paths[protocol.InitialPathID]
	}

	// TODO cope with decreasing number of paths (needed?)
	var selectedPath *path
	var lowerQuota, currentQuota uint
	var ok bool

	// Max possible value for lowerQuota at the beginning
	lowerQuota = ^uint(0)

pathLoop:
	for pathID, pth := range s.paths {

		//cyb
		//fmt.Println("---selectPathRoundRobin->pathID",pathID,"----")
		// Don't block path usage if we retransmit, even on another path
		if !hasRetransmission && !pth.SendingAllowed() {
			continue pathLoop
		}

		// If this path is potentially failed, do no consider it for sending
		if pth.potentiallyFailed.Get() {
			continue pathLoop
		}

		// XXX Prevent using initial pathID if multiple paths
		if pathID == protocol.InitialPathID {
			continue pathLoop
		}

		currentQuota, ok = sch.quotas[pathID]
		if !ok {
			sch.quotas[pathID] = 0
			currentQuota = 0
		}

		if currentQuota < lowerQuota {
			selectedPath = pth
			lowerQuota = currentQuota
		}
	}

	return selectedPath

}

func (sch *scheduler) selectPathLowLatency(s *session, hasRetransmission bool, hasStreamRetransmission bool, fromPth *path) *path {
	// XXX Avoid using PathID 0 if there is more than 1 path
	if len(s.paths) <= 1 {
		if !hasRetransmission && !s.paths[protocol.InitialPathID].SendingAllowed() {
			return nil
		}
		return s.paths[protocol.InitialPathID]
	}

	// FIXME Only works at the beginning... Cope with new paths during the connection
	if hasRetransmission && hasStreamRetransmission && fromPth.rttStats.SmoothedRTT() == 0 {
		// Is there any other path with a lower number of packet sent?
		currentQuota := sch.quotas[fromPth.pathID]
		for pathID, pth := range s.paths {
			if pathID == protocol.InitialPathID || pathID == fromPth.pathID {
				continue
			}
			// The congestion window was checked when duplicating the packet
			if sch.quotas[pathID] < currentQuota {
				return pth
			}
		}
	}

	var selectedPath *path
	var lowerRTT time.Duration
	var currentRTT time.Duration
	selectedPathID := protocol.PathID(255)

pathLoop:
	for pathID, pth := range s.paths {
		// Don't block path usage if we retransmit, even on another path
		if !hasRetransmission && !pth.SendingAllowed() {
			continue pathLoop
		}

		// If this path is potentially failed, do not consider it for sending
		if pth.potentiallyFailed.Get() {
			continue pathLoop
		}

		// XXX Prevent using initial pathID if multiple paths
		if pathID == protocol.InitialPathID {
			continue pathLoop
		}

		currentRTT = pth.rttStats.SmoothedRTT()

		// Prefer staying single-path if not blocked by current path
		// Don't consider this sample if the smoothed RTT is 0
		if lowerRTT != 0 && currentRTT == 0 {
			continue pathLoop
		}

		// Case if we have multiple paths unprobed
		if currentRTT == 0 {
			currentQuota, ok := sch.quotas[pathID]
			if !ok {
				sch.quotas[pathID] = 0
				currentQuota = 0
			}
			lowerQuota, _ := sch.quotas[selectedPathID]
			if selectedPath != nil && currentQuota > lowerQuota {
				continue pathLoop
			}
		}

		if currentRTT != 0 && lowerRTT != 0 && selectedPath != nil && currentRTT >= lowerRTT {
			continue pathLoop
		}

		// Update
		lowerRTT = currentRTT
		selectedPath = pth
		selectedPathID = pathID
	}

	return selectedPath
}

// selectPathReceiverDriven uses the ReceiverDrivenController to select the best path.
// On the sender side, this responds to implicit signals from the receiver.
func (sch *scheduler) selectPathReceiverDriven(s *session, hasRetransmission bool, hasStreamRetransmission bool, fromPth *path) *path {
	if sch.rdController == nil || !sch.rdController.PathsClassified() {
		return sch.selectPathRoundRobin(s, hasRetransmission, hasStreamRetransmission, fromPth)
	}

	// Let the controller select the path based on current state
	selected := sch.rdController.SelectPathForData(s.paths, hasRetransmission)

	// If probe is active, track probe packets sent
	if sch.rdController.IsProbeActive() && selected != nil {
		cellID := sch.rdController.GetCellularPathID()
		if selected.pathID == cellID {
			sch.rdController.OnProbeSent()
		}
	}

	// Check probe timeout
	sch.rdController.CheckProbeTimeout()

	if selected == nil {
		return sch.selectPathRoundRobin(s, hasRetransmission, hasStreamRetransmission, fromPth)
	}
	return selected
}

// selectPathBLEST implements the BLEST scheduler (CoNEXT 2016).
// It avoids sending on slow paths that would cause head-of-line blocking at the receiver.
func (sch *scheduler) selectPathBLEST(s *session, hasRetransmission bool, hasStreamRetransmission bool, fromPth *path) *path {
	if sch.quotas == nil {
		sch.setup()
	}
	if len(s.paths) <= 1 {
		if !hasRetransmission && !s.paths[protocol.InitialPathID].SendingAllowed() {
			return nil
		}
		return s.paths[protocol.InitialPathID]
	}

	const blestThreshold = 0.5

	// First pass: find the fastest path (lowest smoothed RTT)
	var fastPath *path
	var fastRTT time.Duration
	for pathID, pth := range s.paths {
		if pathID == protocol.InitialPathID {
			continue
		}
		if pth.potentiallyFailed.Get() {
			continue
		}
		if !hasRetransmission && !pth.SendingAllowed() {
			continue
		}
		rtt := pth.rttStats.SmoothedRTT()
		if rtt == 0 {
			continue
		}
		if fastPath == nil || rtt < fastRTT {
			fastPath = pth
			fastRTT = rtt
		}
	}

	if fastPath == nil {
		return sch.selectPathRoundRobin(s, hasRetransmission, hasStreamRetransmission, fromPth)
	}
	fastCWND := float64(fastPath.sentPacketHandler.GetCongestionWindow())

	// Second pass: filter out paths that would cause HoL blocking
	var bestPath *path
	var bestRTT time.Duration
	for pathID, pth := range s.paths {
		if pathID == protocol.InitialPathID {
			continue
		}
		if pth.potentiallyFailed.Get() {
			continue
		}
		if !hasRetransmission && !pth.SendingAllowed() {
			continue
		}
		rtt := pth.rttStats.SmoothedRTT()
		if rtt == 0 {
			if bestPath == nil {
				bestPath = pth
			}
			continue
		}

		cwnd := pth.sentPacketHandler.GetCongestionWindow()
		inflight := pth.sentPacketHandler.GetBytesInFlight()
		space := float64(cwnd) - float64(inflight)

		if space > 0 && pth != fastPath {
			lambda := (float64(rtt)/float64(fastRTT) - 1.0) * fastCWND / space
			if lambda > blestThreshold {
				continue
			}
		}

		if bestPath == nil || (rtt > 0 && (bestRTT == 0 || rtt < bestRTT)) {
			bestPath = pth
			bestRTT = rtt
		}
	}

	if bestPath == nil {
		return fastPath
	}
	return bestPath
}

// selectPathECF implements the Earliest Completion First scheduler.
// It picks the path on which the next packet would be delivered earliest.
func (sch *scheduler) selectPathECF(s *session, hasRetransmission bool, hasStreamRetransmission bool, fromPth *path) *path {
	if sch.quotas == nil {
		sch.setup()
	}
	if len(s.paths) <= 1 {
		if !hasRetransmission && !s.paths[protocol.InitialPathID].SendingAllowed() {
			return nil
		}
		return s.paths[protocol.InitialPathID]
	}

	var bestPath *path
	var bestCompletion time.Duration
	bestCompletion = time.Duration(1<<63 - 1) // max duration

	for pathID, pth := range s.paths {
		if pathID == protocol.InitialPathID {
			continue
		}
		if pth.potentiallyFailed.Get() {
			continue
		}
		if !hasRetransmission && !pth.SendingAllowed() {
			continue
		}

		rtt := pth.rttStats.SmoothedRTT()
		if rtt == 0 {
			// Unprobed path: use round-robin quota as tiebreaker
			if bestPath == nil {
				bestPath = pth
				bestCompletion = 0
			}
			continue
		}

		cwnd := pth.sentPacketHandler.GetCongestionWindow()
		inflight := pth.sentPacketHandler.GetBytesInFlight()

		var completion time.Duration
		if inflight >= cwnd {
			// Must wait for ACK to open window before this packet can go out
			wait := time.Duration(float64(rtt) * float64(inflight-cwnd+1) / float64(cwnd))
			completion = wait + rtt
		} else {
			completion = rtt
		}

		if completion < bestCompletion {
			bestCompletion = completion
			bestPath = pth
		}
	}

	if bestPath == nil {
		return sch.selectPathRoundRobin(s, hasRetransmission, hasStreamRetransmission, fromPth)
	}
	return bestPath
}

// Lock of s.paths must be held
func (sch *scheduler) selectPath(s *session, hasRetransmission bool, hasStreamRetransmission bool, fromPth *path) *path {
	switch sch.schedulerType {
	case "minrtt":
		return sch.selectPathLowLatency(s, hasRetransmission, hasStreamRetransmission, fromPth)
	case "blest":
		return sch.selectPathBLEST(s, hasRetransmission, hasStreamRetransmission, fromPth)
	case "ecf":
		return sch.selectPathECF(s, hasRetransmission, hasStreamRetransmission, fromPth)
	case "xlink":
		return sch.selectPathXLINK(s, hasRetransmission, hasStreamRetransmission, fromPth)
	case "mams":
		return sch.selectPathMAMS(s, hasRetransmission, hasStreamRetransmission, fromPth)
	case "rd":
		if sch.rdController != nil && sch.rdController.config.Enabled {
			return sch.selectPathReceiverDriven(s, hasRetransmission, hasStreamRetransmission, fromPth)
		}
		return sch.selectPathRoundRobin(s, hasRetransmission, hasStreamRetransmission, fromPth)
	default:
		return sch.selectPathRoundRobin(s, hasRetransmission, hasStreamRetransmission, fromPth)
	}
}

// Lock of s.paths must be free (in case of log print)
func (sch *scheduler) performPacketSending(s *session, windowUpdateFrames []*wire.WindowUpdateFrame, pth *path) (*ackhandler.Packet, bool, error) {
	// add a retransmittable frame
	if pth.sentPacketHandler.ShouldSendRetransmittablePacket() {
		s.packer.QueueControlFrame(&wire.PingFrame{}, pth)
	}

	packet, err := s.packer.PackPacket(pth)

	if err != nil || packet == nil {
		return nil, false, err
	}

	if err = s.sendPackedPacket(packet, pth); err != nil {
		return nil, false, err
	}

	// send every window update twice
	for _, f := range windowUpdateFrames {
		s.packer.QueueControlFrame(f, pth)
	}

	// Packet sent, so update its quota
	sch.quotas[pth.pathID]++

	// Provide some logging if it is the last packet
	for _, frame := range packet.frames {
		switch frame := frame.(type) {
		case *wire.StreamFrame:
			if frame.FinBit {
				// Last packet to send on the stream, print stats
				s.pathsLock.RLock()
				var f *os.File = nil
				//if s.perspective == protocol.PerspectiveClient {
				//	f, err = os.OpenFile(sch.zcpClientLogger, os.O_APPEND|os.O_WRONLY, 0644)
				//	if err != nil {
				//		fmt.Println(err)
				//	}
				//} else {
				//	f, err = os.OpenFile(sch.zcpServerLogger, os.O_APPEND|os.O_WRONLY, 0644)
				//	if err != nil {
				//		fmt.Println(err)
				//	}
				//}
				utils.Infof("Info for stream %x of %x", frame.StreamID, s.connectionID)
				
				for pathID, pth := range s.paths {
					sntPkts, sntRetrans, sntLost := pth.sentPacketHandler.GetStatistics()
					rcvPkts := pth.receivedPacketHandler.GetStatistics()
					utils.Infof("Path %x: sent %d retrans %d lost %d; rcv %d rtt %v", pathID, sntPkts, sntRetrans, sntLost, rcvPkts, pth.rttStats.SmoothedRTT())
					fmt.Println("Path %x: sent %d retrans %d lost %d; rcv %d rtt %v", pathID, sntPkts, sntRetrans, sntLost, rcvPkts, pth.rttStats.SmoothedRTT())
					
					_, err = fmt.Fprintf(f, "%x,%x,%x,%d,%d,%d,%d,%v \n", frame.StreamID, s.connectionID, pathID, sntPkts, sntRetrans, sntLost, rcvPkts, pth.rttStats.SmoothedRTT())
					if err != nil {
						fmt.Println(err)
					}
				}
				s.pathsLock.RUnlock()
			}
		default:
		}
	}

	pkt := &ackhandler.Packet{
		PacketNumber:    packet.number,
		Frames:          packet.frames,
		Length:          protocol.ByteCount(len(packet.raw)),
		EncryptionLevel: packet.encryptionLevel,
	}

	return pkt, true, nil
}

// Lock of s.paths must be free
func (sch *scheduler) ackRemainingPaths(s *session, totalWindowUpdateFrames []*wire.WindowUpdateFrame) error {
	s.pathsLock.RLock()
	defer s.pathsLock.RUnlock()

	windowUpdateFrames := totalWindowUpdateFrames
	if len(windowUpdateFrames) == 0 {
		windowUpdateFrames = s.getWindowUpdateFrames(s.peerBlocked)
	}
	for _, pthTmp := range s.paths {
		ackTmp := pthTmp.GetAckFrame()
		for _, wuf := range windowUpdateFrames {
			s.packer.QueueControlFrame(wuf, pthTmp)
		}
		if ackTmp != nil || len(windowUpdateFrames) > 0 {
			if pthTmp.pathID == protocol.InitialPathID && ackTmp == nil {
				continue
			}

			// --- Mechanism 2: ACK Routing ---
			// Determine which path to actually send this ACK on.
			// Normally ACK goes on the same path, but when receiver-driven
			// ACK routing is active, WiFi ACKs get rerouted to cellular.
			sendOnPath := pthTmp
			if sch.rdController != nil && sch.rdController.ShouldRouteACKViaCellular(pthTmp.pathID) {
				cellID := sch.rdController.GetCellularPathID()
				if cellPth, ok := s.paths[cellID]; ok && cellPth.open.Get() {
					sendOnPath = cellPth
					utils.Debugf("[RD] ACK routing: rerouting WiFi ACK (path %d) via cellular (path %d)", pthTmp.pathID, cellID)
				}
			}

			swf := pthTmp.GetStopWaitingFrame(false)
			if swf != nil {
				s.packer.QueueControlFrame(swf, sendOnPath)
			}
			s.packer.QueueControlFrame(ackTmp, sendOnPath)

			var packet *packedPacket
			var err error
			if ackTmp != nil {
				packet, err = s.packer.PackAckPacket(sendOnPath)
			} else {
				packet, err = s.packer.PackPacket(sendOnPath)
			}
			if err != nil {
				return err
			}
			err = s.sendPackedPacket(packet, sendOnPath)
			if err != nil {
				return err
			}
		}
	}
	s.peerBlocked = false
	return nil
}

func (sch *scheduler) sendPacket(s *session) error {
	var pth *path

	// Update leastUnacked value of paths
	s.pathsLock.RLock()
	for _, pthTmp := range s.paths {
		pthTmp.SetLeastUnacked(pthTmp.sentPacketHandler.GetLeastUnacked())
	}
	s.pathsLock.RUnlock()

	// get WindowUpdate frames
	// this call triggers the flow controller to increase the flow control windows, if necessary
	windowUpdateFrames := s.getWindowUpdateFrames(false)
	for _, wuf := range windowUpdateFrames {
		s.packer.QueueControlFrame(wuf, pth)
	}

	// Repeatedly try sending until we don't have any more data, or run out of the congestion window
	for {
		// We first check for retransmissions
		hasRetransmission, retransmitHandshakePacket, fromPth := sch.getRetransmission(s)
		// XXX There might still be some stream frames to be retransmitted
		hasStreamRetransmission := s.streamFramer.HasFramesForRetransmission()

		// Select the path here
		s.pathsLock.RLock()
		pth = sch.selectPath(s, hasRetransmission, hasStreamRetransmission, fromPth)
		s.pathsLock.RUnlock()

		// XXX No more path available, should we have a new QUIC error message?
		if pth == nil {
			windowUpdateFrames := s.getWindowUpdateFrames(false)
			return sch.ackRemainingPaths(s, windowUpdateFrames)
		}

		// If we have an handshake packet retransmission, do it directly
		if hasRetransmission && retransmitHandshakePacket != nil {
			s.packer.QueueControlFrame(pth.sentPacketHandler.GetStopWaitingFrame(true), pth)
			packet, err := s.packer.PackHandshakeRetransmission(retransmitHandshakePacket, pth)
			if err != nil {
				return err
			}
			if err = s.sendPackedPacket(packet, pth); err != nil {
				return err
			}
			continue
		}

		// XXX Some automatic ACK generation should be done someway
		var ack *wire.AckFrame
		ack = pth.GetAckFrame()
		if ack != nil {
			s.packer.QueueControlFrame(ack, pth)
		}
		if ack != nil || hasStreamRetransmission {
			swf := pth.sentPacketHandler.GetStopWaitingFrame(hasStreamRetransmission)
			if swf != nil {
				s.packer.QueueControlFrame(swf, pth)
			}
		}

		// Also add CLOSE_PATH frames, if any
		for cpf := s.streamFramer.PopClosePathFrame(); cpf != nil; cpf = s.streamFramer.PopClosePathFrame() {
			s.packer.QueueControlFrame(cpf, pth)
		}

		// Also add ADD ADDRESS frames, if any
		for aaf := s.streamFramer.PopAddAddressFrame(); aaf != nil; aaf = s.streamFramer.PopAddAddressFrame() {
			s.packer.QueueControlFrame(aaf, pth)
		}

		// Also add PATHS frames, if any
		for pf := s.streamFramer.PopPathsFrame(); pf != nil; pf = s.streamFramer.PopPathsFrame() {
			s.packer.QueueControlFrame(pf, pth)
		}

		pkt, sent, err := sch.performPacketSending(s, windowUpdateFrames, pth)
		if err != nil {
			return err
		}
		windowUpdateFrames = nil
		if !sent {
			// Prevent sending empty packets
			return sch.ackRemainingPaths(s, windowUpdateFrames)
		}

		// Duplicate traffic when it was sent on an unknown performing path
		// FIXME adapt for new paths coming during the connection
		if pth.rttStats.SmoothedRTT() == 0 {
			currentQuota := sch.quotas[pth.pathID]
			// Was the packet duplicated on all potential paths?
		duplicateLoop:
			for pathID, tmpPth := range s.paths {
				if pathID == protocol.InitialPathID || pathID == pth.pathID {
					continue
				}
				if sch.quotas[pathID] < currentQuota && tmpPth.sentPacketHandler.SendingAllowed() {
					// Duplicate it
					pth.sentPacketHandler.DuplicatePacket(pkt)
					break duplicateLoop
				}
			}
		}

		// And try pinging on potentially failed paths
		if fromPth != nil && fromPth.potentiallyFailed.Get() {
			err = s.sendPing(fromPth)
			if err != nil {
				return err
			}
		}
	}
}

